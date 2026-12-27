package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedRecovery(t *testing.T) {
	var visits, expired atomic.Int32
	var allStarted sync.WaitGroup
	allStarted.Add(4)
	b := testBridge(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	old, err := resolve(t.Context(), b.transport, addonURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &mediaSource{initial: old, current: old, transport: b.transport, original: addonURL}
	var readers sync.WaitGroup
	for i := 1; i <= 4; i++ {
		readers.Go(func() {
			resp, err := s.fetch(t.Context(), fmt.Sprintf("bytes=%d-%d", i, i))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || string(data) != fmt.Sprint(i) {
				t.Errorf("bad retry for byte %d", i)
			}
		})
	}
	readers.Wait()
	if visits.Load() != 2 || expired.Load() != 4 || s.failures != 0 {
		t.Fatalf("addon visits=%d, expired reads=%d, failures=%d", visits.Load(), expired.Load(), s.failures)
	}
	old.size++
	if _, err := s.renew(t.Context()); err == nil {
		t.Fatal("accepted a different file")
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
		s := &mediaSource{initial: target, current: target, original: addonURL, transport: tr}
		ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
		defer cancel()
		go func() { _, _ = s.fetch(ctx, "bytes=0-1") }()
		synctest.Wait()
		for range 3 {
			go func() { _, _ = s.fetch(ctx, "bytes=0-1") }()
		}
		<-ctx.Done()
		synctest.Wait()
		if fmt.Sprint(calls) != "[0s 5s 7s 11s]" || s.recovering != nil {
			t.Fatalf("outage retries: %v", calls)
		}
	})
}

func TestInterruptedWindowResumesAtExactOffset(t *testing.T) {
	const start int64 = 10 << 30
	const size = start + 10
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, size-1, size))
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(206)
		io.WriteString(w, "0123")
	}))
	defer backend.Close()
	target := &mediaTarget{url: addonURL, headers: make(http.Header), size: size}
	s := &mediaSource{initial: target, current: target, original: addonURL, transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-%d", start+4, size-1) {
			t.Fatalf("wrong resume offset: %s", r.Header.Get("Range"))
		}
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start+4, size-1, size)}}, Body: io.NopCloser(strings.NewReader("456789"))}, nil
	})}
	r := &windowReader{ctx: t.Context(), source: s, streamURL: backend.URL, window: 64 << 20, limit: size}
	defer r.close()
	buf := make([]byte, 10)
	if n, err := r.ReadAt(buf, start); n != 10 || err != nil || string(buf) != "0123456789" {
		t.Fatalf("read %d %q: %v", n, buf, err)
	}
}

func TestBodyStallTriggersBackoff(t *testing.T) {
	target := &mediaTarget{url: addonURL, headers: make(http.Header), size: 10}
	s := &mediaSource{initial: target, current: target, original: addonURL, transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-9/10"}}, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
	})}
	resp, err := s.fetch(t.Context(), "bytes=0-9")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err = io.ReadAll(resp.Body); err == nil || s.failures != 1 || !s.retryAt.After(time.Now()) {
		t.Fatal("body error did not close the recovery gate")
	}
}
