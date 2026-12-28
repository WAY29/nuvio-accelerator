package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedRecovery(t *testing.T) {
	var visits, expired atomic.Int32
	var allStarted sync.WaitGroup
	allStarted.Add(4)
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "addon.invalid" {
			http.Redirect(w, r, fmt.Sprintf("http://cdn.invalid/%d", visits.Add(1)), 302)
			return
		}
		if r.URL.Path == "/1" && r.Header.Get("Range") != "bytes=0-0" {
			expired.Add(1)
			allStarted.Done()
			allStarted.Wait()
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "v.mp4", time.Time{}, strings.NewReader("0123456789"))
	}))
	old, err := resolve(t.Context(), b.transport, addonURL, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	s := newSource(addonURL, nil, b.transport, old, defaultThreads, &streamStats{})
	var readers sync.WaitGroup
	for i := 1; i <= 4; i++ {
		readers.Go(func() {
			data := make([]byte, 1)
			err := s.download(t.Context(), int64(i), data, nil)
			if err != nil || string(data) != fmt.Sprint(i) {
				t.Errorf("bad retry for byte %d", i)
			}
		})
	}
	readers.Wait()
	if visits.Load() != 2 || expired.Load() != 4 || s.failures != 0 || s.capacity() != 2 {
		t.Fatalf("addon visits=%d, expired reads=%d, failures=%d", visits.Load(), expired.Load(), s.failures)
	}
	old.fingerprint[0]++
	if _, err := s.renew(t.Context()); !errors.Is(err, errChanged) {
		t.Fatal("accepted a different file of the same size")
	}
	old.fingerprint[0]--
	old.size++
	if _, err := s.renew(t.Context()); !errors.Is(err, errChanged) {
		t.Fatal("accepted a different file size")
	}
}

func TestRejectChangedRange(t *testing.T) {
	target := &mediaTarget{url: addonURL, headers: make(http.Header), size: 42, etag: `"original"`}
	calls := 0
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("If-Range") != target.etag {
			t.Fatal("missing strong validator")
		}
		return &http.Response{StatusCode: 206, ContentLength: 2, Header: http.Header{"Content-Range": {"bytes 8-9/42"}, "Etag": {`"replacement"`}}, Body: io.NopCloser(strings.NewReader("ab"))}, nil
	})
	s := newSource(addonURL, nil, tr, target, defaultThreads, &streamStats{})
	for range 2 {
		if err := s.download(t.Context(), 8, make([]byte, 2), nil); !errors.Is(err, errChanged) || calls != 1 || s.stats.downloaded.Load() != 0 {
			t.Fatal("mismatched file not rejected")
		}
	}
}

func TestOutageBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var calls []time.Duration
		tr := transportFunc(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, time.Since(start))
			if len(calls) == 1 {
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"5"}}, Body: http.NoBody}, nil
			}
			return nil, io.EOF
		})
		target := &mediaTarget{url: addonURL, headers: make(http.Header), size: 42}
		s := newSource(addonURL, nil, tr, target, defaultThreads, &streamStats{})
		ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
		defer cancel()
		go func() { _ = s.download(ctx, 0, make([]byte, 2), nil) }()
		synctest.Wait()
		for range 3 {
			go func() { _ = s.download(ctx, 0, make([]byte, 2), nil) }()
		}
		<-ctx.Done()
		synctest.Wait()
		if fmt.Sprint(calls) != "[0s 5s 7s 11s]" || s.active != 0 || s.limit != 1 {
			t.Fatalf("outage retries: %v", calls)
		}
	})
}

func TestInterruptedWindowResumesAtExactOffset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const start int64 = 10 << 30
		const size = start + 10
		target := &mediaTarget{url: addonURL, headers: make(http.Header), size: size}
		calls := 0
		tr := transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			off, body := start, "0123"
			if calls == 2 {
				off, body = start+4, "456789"
			}
			if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-%d", off, size-1) {
				t.Fatalf("wrong resume offset: %s", r.Header.Get("Range"))
			}
			return &http.Response{StatusCode: 206, ContentLength: size - off, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", off, size-1, size)}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		s := newSource(addonURL, nil, tr, target, defaultThreads, &streamStats{})
		buf := make([]byte, 10)
		if err := s.download(t.Context(), start, buf, nil); calls != 2 || err != nil || string(buf) != "0123456789" {
			t.Fatalf("after %d requests got %q: %v", calls, buf, err)
		}
		if s.capacity() != 2 {
			t.Fatal("immediate return to full parallelism")
		}
		time.Sleep(30 * time.Second)
		if s.capacity() != 3 || s.capacity() != 3 {
			t.Fatal("expected one increase after 30s")
		}
		time.Sleep(30 * time.Second)
		if s.capacity() != 4 {
			t.Fatal("concurrency did not recover")
		}
	})
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (b stalledBody) Close() error             { return nil }

func TestBodyStallTriggersBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := &mediaTarget{url: addonURL, headers: make(http.Header), size: 10}
		start := time.Now()
		tr := transportFunc(func(r *http.Request) (*http.Response, error) {
			var body io.ReadCloser = stalledBody{r.Context()}
			if time.Since(start) > 0 {
				body = io.NopCloser(strings.NewReader("0123456789"))
			}
			return &http.Response{StatusCode: 206, ContentLength: 10, Header: http.Header{"Content-Range": {"bytes 0-9/10"}}, Body: body}, nil
		})
		s := newSource(addonURL, nil, tr, target, defaultThreads, &streamStats{})
		if err := s.download(t.Context(), 0, make([]byte, 10), nil); err != nil || time.Since(start) != 21*time.Second || s.limit != 2 {
			t.Fatalf("unexpected stall recovery: %v after %v", err, time.Since(start))
		}
	})
}
