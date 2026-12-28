package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errChanged = errors.New("file identity changed; reopen playback")
	errStalled = errors.New("no data from CDN for 20s")
)

// All requests for the same file share a concurrency limit and one recovery gate.
type mediaSource struct {
	original   string
	headers    http.Header
	transport  http.RoundTripper
	initial    *mediaTarget
	probeBytes int64
	max        int
	stats      *streamStats

	mu                             sync.Mutex
	current                        *mediaTarget
	active, limit, failures        int
	completed                      int
	changed                        chan struct{}
	retryAt, refreshAt, increaseAt time.Time
	refresh, invalid               bool
}

func newSource(original string, headers http.Header, tr http.RoundTripper, target *mediaTarget, threads int, stats *streamStats) *mediaSource {
	log.Printf("CDN URL: %q", target.url)
	stats.downloaded.Add(int64(len(target.head)))
	return &mediaSource{original: original, headers: headers.Clone(), transport: tr, initial: target, current: target,
		probeBytes: int64(len(target.head)), max: threads, limit: threads, stats: stats, changed: make(chan struct{})}
}

func (s *mediaSource) capacity() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures > 0 {
		return 1
	}
	if s.limit < s.max && !time.Now().Before(s.increaseAt) {
		s.limit++
		s.increaseAt = time.Now().Add(30 * time.Second)
		log.Printf("Stable CDN; concurrency limit increased to %d", s.limit)
	}
	return s.limit
}

// During an outage, drain already active requests before allowing just one
// retry. Recheck the gate after sleeping so a canceled seek can't strand it.
func (s *mediaSource) acquire(ctx context.Context) (target *mediaTarget, leader, refresh bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, false, err
		}
		s.mu.Lock()
		if s.invalid {
			s.mu.Unlock()
			return nil, false, false, errChanged
		}
		wait := s.changed
		leader = s.failures > 0
		var timer <-chan time.Time
		if s.active < s.limit && (!leader || s.active == 0) {
			if delay := time.Until(s.retryAt); leader && delay > 0 {
				timer = time.After(delay)
			} else {
				s.active++
				target = s.current
				refresh = leader && s.refresh && s.original != target.url && !time.Now().Before(s.refreshAt)
				s.mu.Unlock()
				return target, leader, refresh, nil
			}
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false, false, ctx.Err()
		case <-wait:
		case <-timer:
		}
	}
}

func (s *mediaSource) finish(target *mediaTarget, leader, refreshed bool, err error, status int, retryAfter time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	close(s.changed)
	s.changed = make(chan struct{})
	if errors.Is(err, errChanged) {
		s.invalid = true
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if refreshed {
		s.refreshAt = time.Now().Add(15 * time.Second)
		s.current = target
	}
	if err == nil {
		s.completed++
		if s.completed == 4 || s.completed%32 == 0 {
			log.Print("Streaming; ", s.stats.summary())
		}
		if leader {
			s.failures = 0
			s.increaseAt = time.Now().Add(30 * time.Second)
			log.Printf("CDN recovered; concurrency limit %d", s.limit)
		}
		return
	}
	if !leader && s.failures > 0 {
		// One backoff per outage, but honor a sibling's longer Retry-After.
		if until := time.Now().Add(retryAfter); until.After(s.retryAt) {
			s.retryAt = until
		}
		return
	}
	delay := max(time.Second<<min(s.failures, 4), retryAfter)
	s.failures++
	s.retryAt = time.Now().Add(delay)
	s.refresh = status == 401 || status == 403 || status == 404 || status == 410 || status == 502 || status/100 == 3 || (s.failures >= 2 && status != 429 && status != 503)
	s.limit = max(1, s.limit/2)
	log.Printf("CDN unavailable: %v; retry in %s with one connection (failure %d, limit %d)", err, delay.Round(time.Millisecond), s.failures, s.limit)
}

// A signed URL may change without an ETag. Also verify the original probe
// bytes so a same-sized replacement cannot silently replace the movie's head.
func (s *mediaSource) renew(ctx context.Context) (*mediaTarget, error) {
	next, err := resolve(ctx, s.transport, s.original, s.headers, s.probeBytes)
	if err != nil {
		return nil, err
	}
	s.stats.downloaded.Add(int64(len(next.head)))
	if next.size != s.initial.size || next.fingerprint != s.initial.fingerprint || (s.initial.etag != "" && next.etag != s.initial.etag) {
		return nil, errChanged
	}
	next.head = nil
	log.Printf("CDN URL: %q", next.url)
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

// Publish contiguous bytes as they arrive. An interrupted body only retries
// its missing suffix, even if the player already consumed the first bytes.
func (s *mediaSource) download(ctx context.Context, start int64, dst []byte, publish func(int)) error {
	pos := 0
	for attempt := 0; ; attempt++ {
		target, leader, refresh, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		if refresh {
			log.Print("Refreshing playback URL from addon")
			var next *mediaTarget
			next, err = s.renew(ctx)
			if err == nil {
				target = next
			}
		}
		var status int
		var delay time.Duration
		if err == nil {
			status, delay, err = s.readRange(ctx, target, start+int64(pos), dst[pos:], func(n int) {
				pos += n
				s.stats.downloaded.Add(int64(n))
				if publish != nil {
					publish(pos)
				}
			})
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		s.finish(target, leader, refresh, err, status, delay)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if errors.Is(err, errChanged) || attempt >= 5 {
			log.Printf("Playback interrupted at byte %d: %v", start+int64(pos), err)
			return err
		}
	}
}

func (s *mediaSource) readRange(ctx context.Context, target *mediaTarget, start int64, dst []byte, progress func(int)) (int, time.Duration, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.url, nil)
	if err != nil {
		return 0, 0, errors.New("invalid resolved URL")
	}
	req.Header = target.headers.Clone()
	end := start + int64(len(dst)) - 1
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if strings.HasPrefix(target.etag, `"`) {
		req.Header.Set("If-Range", target.etag)
	}
	resp, err := s.transport.RoundTrip(req)
	if err != nil {
		return 0, 0, errors.New(networkFailure(err))
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	if code != http.StatusPartialContent {
		return code, retryDelay(resp.Header.Get("Retry-After")), fmt.Errorf("HTTP %d for range starting at %d", code, start)
	}
	if tag := resp.Header.Get("ETag"); target.etag != "" && tag != "" && tag != target.etag {
		return code, 0, errChanged
	}
	encoding := resp.Header.Get("Content-Encoding")
	if resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, end, target.size) ||
		(resp.ContentLength >= 0 && resp.ContentLength != int64(len(dst))) || (encoding != "" && !strings.EqualFold(encoding, "identity")) {
		return code, 0, errors.New("unexpected CDN byte range or encoding")
	}
	// Bound inactivity only while reading this response, never idle pool sockets.
	const stall = 20 * time.Second
	timer := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer timer.Stop()
	for {
		n, err := resp.Body.Read(dst)
		if n == len(dst) {
			if err == io.EOF || (err == nil && atEOF(resp.Body)) {
				progress(n)
				return code, 0, nil
			}
			return code, 0, errors.New("invalid range body length")
		}
		if n > 0 {
			timer.Reset(stall)
			progress(n)
			dst = dst[n:]
		}
		if context.Cause(ctx) == errStalled {
			return code, 0, errStalled
		}
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return code, 0, errors.New(networkFailure(err))
		}
	}
}
