package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTailAndHeadInOneRequest(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdefg"), 64<<10)
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "movie", time.Time{}, bytes.NewReader(data))
	}))
	id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, nil, 200)
	got, h := request(t, "GET", b.base+"/play/"+string(id), "", http.Header{"Range": {"bytes=-64,8-99"}}, 206)
	_, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	parts := multipart.NewReader(bytes.NewReader(got), params["boundary"])
	for _, want := range [][]byte{data[len(data)-64:], data[8:100]} {
		part, err := parts.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(part)
		if err != nil || !bytes.Equal(body, want) {
			t.Fatalf("wrong part: %q %v", body, err)
		}
	}
}

func TestConfiguredStreamRecoversAfter502(t *testing.T) {
	cfg := defaults()
	cfg.threads, cfg.chunkMiB = 2, 2
	data := bytes.Repeat([]byte("abcdefghijklmnop"), (6*mib+probeSize)/16)
	var resolutions, blocks atomic.Int32
	b := testConfiguredBridge(t, cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "addon.invalid" {
			http.Redirect(w, r, fmt.Sprintf("http://cdn.invalid/movie/%d", resolutions.Add(1)), 302)
			return
		}
		if interval := r.Header.Get("Range"); interval != "bytes=0-262143" {
			var first, last int64
			if _, err := fmt.Sscanf(interval, "bytes=%d-%d", &first, &last); err != nil || last-first+1 != 2*mib {
				t.Errorf("unexpected configured range %q", interval)
			}
			if r.URL.Path == "/movie/1" {
				w.WriteHeader(502)
				return
			}
			blocks.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "movie", time.Time{}, bytes.NewReader(data))
	}))
	id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, nil, 200)
	// The local response has no validators. ServeContent must ignore this stale
	// range and the reader must also deliver the entire file, not just 101 bytes.
	got, _ := request(t, "GET", b.base+"/play/"+string(id), "", http.Header{"Range": {"bytes=5000000-5000100"}, "If-Range": {`"stale"`}}, 200)
	if !bytes.Equal(got, data) || resolutions.Load() != 2 || blocks.Load() != 3 || b.live.Load().source.capacity() != 1 {
		t.Fatalf("received %d bytes; addon visits=%d blocks=%d", len(got), resolutions.Load(), blocks.Load())
	}
}

func TestBoundedWindowAndSeekReuse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data := bytes.Repeat([]byte("abcdefghijklmnopq"), 2*mib)
		var requests atomic.Int32
		tr := transportFunc(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "video", time.Time{}, bytes.NewReader(data))
			resp := w.Result()
			resp.Request = r
			return resp, nil
		})
		target, err := resolve(t.Context(), tr, addonURL, nil, probeSize)
		if err != nil {
			t.Fatal(err)
		}
		s := newSource(addonURL, nil, tr, target, 4, &streamStats{})
		window := defaults().prefetchWindow("67108864")
		p := newPrefetcher(t.Context(), s, window)
		r := &windowReader{ctx: t.Context(), p: p, limit: target.size}
		buf := make([]byte, 32<<10)
		for off := 0; off <= 3*mib; off += len(buf) {
			if _, err := r.ReadAt(buf, int64(off)); err != nil || !bytes.Equal(buf, data[off:off+len(buf)]) {
				t.Fatalf("start at %d: %v", off, err)
			}
		}
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		if requests.Load() != 5 || s.stats.downloaded.Load() != probeSize+window || len(p.blocks) != 4 {
			t.Fatalf("paused player: %d requests; %s", requests.Load(), s.stats.summary())
		}
		if _, err := r.ReadAt(buf[:100], 8*mib); err != nil || !bytes.Equal(buf[:100], data[8*mib:8*mib+100]) || requests.Load() != 5 {
			t.Fatal("in-window seek re-downloaded data")
		}
		var meter speedMeter
		if !strings.Contains(meter.status(p), "16.2 MiB") {
			t.Fatal("unexpected status: ", meter.status(p))
		}
	})
}

func TestSeekCancelsOnlyObsoleteReads(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdefg"), 512<<10)
	canceled := make(chan struct{})
	var calls atomic.Int32
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "video/mp4")
		if r.Header.Get("Range") == "bytes=262144-1310719" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 262144-1310719/%d", len(data)))
			w.Header().Set("Content-Length", "1048576")
			w.WriteHeader(206)
			w.Write(data[probeSize : probeSize+128<<10])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(canceled)
			return
		}
		http.ServeContent(w, r, "v", time.Time{}, bytes.NewReader(data))
	}))
	id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, http.Header{"X-Mpv-Cache-Bytes": {"16777216"}}, 200)
	play := b.base + "/play/" + string(id)
	resp, err := control.Get(play)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, probeSize+64<<10)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !bytes.Equal(buf, data[:len(buf)]) {
		t.Fatalf("did not stream a partial block: %v", err)
	}
	got, _ := request(t, "GET", play, "", http.Header{"Range": {"bytes=262145-262199"}}, 206)
	if !bytes.Equal(got, data[262145:262200]) || calls.Load() != 2 {
		t.Fatal("did not share the in-flight range")
	}
	got, _ = request(t, "GET", play, "", http.Header{"Range": {"bytes=-100"}}, 206)
	if !bytes.Equal(got, data[len(data)-100:]) || calls.Load() != 3 {
		t.Fatal("tail probe started extra requests")
	}
	select {
	case <-canceled:
		t.Fatal("tail probe evicted the playhead")
	default:
	}
	got, _ = request(t, "GET", play, "", http.Header{"Range": {"bytes=5242880-"}}, 206)
	if !bytes.Equal(got, data[5*mib:]) {
		t.Fatal("bad seek result")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("obsolete range still active")
	}
	if b.live.Load().source.capacity() != 4 {
		t.Fatal("seek treated as network error")
	}
}

func TestCanceledPlaybackStopsBlockedRead(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-262143" {
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "v", time.Time{}, bytes.NewReader(make([]byte, mib)))
			return
		}
		close(started)
		<-r.Context().Done()
		close(stopped)
	}))
	register := b.base + "/" + b.secret + "/handle"
	id, _ := request(t, "POST", register, addonURL, nil, 200)
	resp, err := control.Get(b.base + "/play/" + string(id))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("worker did not start")
	}
	request(t, "DELETE", register, "", nil, 204)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("worker still running")
	}
}
