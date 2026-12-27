package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// All ranges of one playback share one recovery gate. During an outage only
// one worker talks to the addon/CDN; the others wait or leave on seek/stop.
type mediaSource struct {
	original  string
	headers   http.Header
	transport http.RoundTripper
	initial   *mediaTarget

	mu                 sync.Mutex
	current            *mediaTarget
	recovering         chan struct{}
	failures           int
	retryAt, refreshAt time.Time
}

func (s *mediaSource) acquire(ctx context.Context) (target *mediaTarget, leader, refresh bool, err error) {
	for {
		s.mu.Lock()
		wait := s.recovering
		if wait == nil {
			target = s.current
			if s.failures == 0 {
				s.mu.Unlock()
				return target, false, false, nil
			}
			s.recovering = make(chan struct{})
			delay := time.Until(s.retryAt)
			refresh = s.original != target.url && !s.retryAt.Before(s.refreshAt)
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return target, true, false, ctx.Err()
			case <-time.After(delay):
				return target, true, refresh, nil
			}
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false, false, ctx.Err()
		case <-wait:
		}
	}
}

func (s *mediaSource) finish(target *mediaTarget, leader, refresh bool, err error, retryAfter time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if leader {
		close(s.recovering)
		s.recovering = nil
	} else if target != s.current || s.failures != 0 {
		return // A sibling already reported this outage.
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if err == nil {
		if leader {
			log.Print("CDN recovered; resuming parallel reads")
			s.current = target
			s.failures = 0
		}
		return
	}
	delay := max(time.Second<<min(s.failures, 4), retryAfter)
	s.failures++
	s.retryAt = time.Now().Add(delay)
	if refresh {
		s.refreshAt = time.Now().Add(15 * time.Second)
	}
	log.Printf("CDN unavailable: %v; retry in %s with one connection (failure %d)", err, delay.Round(time.Millisecond), s.failures)
}

// Never stitch bytes from a replacement file into the old stream.
func (s *mediaSource) renew(ctx context.Context) (*mediaTarget, error) {
	next, err := resolve(ctx, s.transport, s.original, s.headers)
	if err != nil {
		return nil, err
	}
	if next.size != s.initial.size || (s.initial.etag != "" && next.etag != "" && next.etag != s.initial.etag) {
		return nil, errors.New("refreshed file differs in size or ETag; reopen playback")
	}
	return next, nil
}

func retryDelay(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 31); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return time.Until(date)
	}
	return 0
}

func (s *mediaSource) fetch(ctx context.Context, interval string) (*http.Response, error) {
	// Hydraria already resumes a truncated range at its last delivered byte.
	// Here retry only before writing headers, once per incoming request.
	for attempt := 0; ; attempt++ {
		target, leader, refresh, err := s.acquire(ctx)
		if err != nil && !leader {
			return nil, err
		}
		if refresh {
			log.Print("Refreshing playback URL from addon")
			target, err = s.renew(ctx)
		}
		var resp *http.Response
		var retryAfter time.Duration
		if err == nil {
			resp, retryAfter, err = s.readRange(ctx, target, interval)
		}
		if ctx.Err() != nil {
			if err == nil {
				resp.Body.Close()
			}
			err = ctx.Err()
		}
		s.finish(target, leader, refresh, err, retryAfter)
		if err == nil {
			resp.Body = &monitoredBody{ReadCloser: resp.Body, failed: func(cause error) {
				if ctx.Err() == nil {
					s.finish(target, false, false, errors.New(networkFailure(cause)), 0)
				}
			}}
			return resp, nil
		}
		if attempt != 0 || ctx.Err() != nil {
			return nil, err
		}
	}
}

func (s *mediaSource) readRange(ctx context.Context, target *mediaTarget, interval string) (*http.Response, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.url, nil)
	if err != nil {
		return nil, 0, errors.New("invalid resolved URL")
	}
	req.Header = target.headers.Clone()
	req.Header.Set("Range", interval)
	resp, err := s.transport.RoundTrip(req)
	if err != nil {
		return nil, 0, errors.New(networkFailure(err))
	}
	etag := resp.Header.Get("ETag")
	if !matchesRange(resp, interval, target.size) || (s.initial.etag != "" && etag != "" && etag != s.initial.etag) {
		resp.Body.Close()
		return nil, retryDelay(resp.Header.Get("Retry-After")), fmt.Errorf("unexpected range or file identity: HTTP %d", resp.StatusCode)
	}
	return resp, 0, nil
}

// A request can return valid 206 headers and then stall or break mid-body.
type monitoredBody struct {
	io.ReadCloser
	failed func(error)
}

func (b *monitoredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.failed(err)
	}
	return n, err
}

func (s *mediaSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", s.initial.mime)
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(s.initial.size, 10))
		return
	}
	resp, err := s.fetch(r.Context(), r.Header.Get("Range"))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Range", resp.Header.Get("Content-Range"))
	if resp.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil && r.Context().Err() == nil {
		panic(http.ErrAbortHandler)
	}
}
