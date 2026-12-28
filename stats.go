package main

import (
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

type streamStats struct {
	opened, reused, downloaded atomic.Int64
}

type trackedTransport struct {
	base  http.RoundTripper
	stats *streamStats
}

func (tr trackedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Reused {
				tr.stats.reused.Add(1)
			} else {
				tr.stats.opened.Add(1)
			}
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil && req.Context().Err() == nil {
				log.Printf("TLS handshake failed: %s", networkFailure(err))
			}
		},
	}
	return tr.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}

func (s *streamStats) summary() string {
	return fmt.Sprintf("connections: new=%d reused=%d, downloaded=%.1f MiB", s.opened.Load(), s.reused.Load(), float64(s.downloaded.Load())/mib)
}

// Sample only while the window is open. Never keep a reference to a retired
// playback's buffers or append per-second samples to the log history.
type speedMeter struct {
	stats *streamStats
	last  time.Time
	bytes int64
	rate  float64
}

func (m *speedMeter) status(p *prefetcher) string {
	if p == nil {
		return "等待播放"
	}
	s := p.source
	stats := s.stats
	now := time.Now()
	total := stats.downloaded.Load()
	if m.stats != stats {
		*m = speedMeter{stats: stats, last: now, bytes: total}
	}
	if elapsed := now.Sub(m.last); elapsed >= 500*time.Millisecond {
		m.rate = float64(total-m.bytes) / mib / elapsed.Seconds()
		m.bytes, m.last = total, now
	}
	used := int64(0)
	p.mu.Lock()
	for _, b := range p.blocks {
		used += max(0, b.start+int64(b.filled)-max(p.position, b.start))
	}
	p.mu.Unlock()
	s.mu.Lock()
	active, limit := s.active, s.limit
	s.mu.Unlock()
	newConns, reused := stats.opened.Load(), stats.reused.Load()
	return fmt.Sprintf("%.1f MiB/s   ·   并发 %d/%d   ·   复用 %.1f%%   ·   已下载 %.1f MiB   ·   预取 %.1f/%.0f MiB",
		m.rate, active, limit, float64(reused)*100/float64(max(1, newConns+reused)), float64(total)/mib, float64(used)/mib, float64(p.window)/mib)
}
