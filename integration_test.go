//go:build integration

package main

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Not aligned with any block boundary, so out-of-order or duplicate blocks
// are visible without keeping a second copy of the 1 GiB fixture in memory.
type pattern []byte

func (data pattern) ReadAt(dst []byte, off int64) (int, error) {
	written := 0
	for written < len(dst) {
		written += copy(dst[written:], data[(off+int64(written))%int64(len(data)):])
	}
	return written, nil
}

func TestLongStream(t *testing.T) {
	const size = 1 << 30
	data := make(pattern, mib+7)
	rand.New(rand.NewSource(5)).Read(data)
	var sockets sync.Map
	var calls, active, peak atomic.Int32
	allStarted := make(chan struct{})
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sockets.Store(r.RemoteAddr, true)
		call := calls.Add(1)
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		if call == 5 {
			close(allStarted)
		}
		var start, last int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &last); err != nil || last >= size || last < start || last-start >= 16*mib {
			t.Errorf("bad request %q", r.Header.Get("Range"))
			w.WriteHeader(416)
			return
		}
		length := last - start + 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, last, size))
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(206)
		part := io.NewSectionReader(data, start, length)
		if call >= 2 && call <= 5 {
			// Do not let the first block finish until the player consumed enough
			// of its live prefix to unlock all four prefetchers.
			if call == 2 {
				io.CopyN(w, part, 4*mib)
			}
			select {
			case <-allStarted:
			case <-r.Context().Done():
				return
			case <-time.After(8 * time.Second):
				t.Error("did not start four ranges")
				return
			}
		}
		io.Copy(w, part)
	}))
	id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, nil, 200)
	resp, err := (&http.Client{Timeout: 90 * time.Second}).Get(b.base + "/play/" + string(id))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, want := make([]byte, 128<<10), make([]byte, 128<<10)
	for off := int64(0); off < size; off += int64(len(got)) {
		data.ReadAt(want, off)
		if _, err := io.ReadFull(resp.Body, got); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("stream mismatch at %d: %v", off, err)
		}
	}
	if !atEOF(resp.Body) {
		t.Fatal("trailing data")
	}
	connections := 0
	sockets.Range(func(_, _ any) bool { connections++; return true })
	s := b.live.Load().source.stats
	t.Logf("1 GiB checked byte-for-byte: requests=%d TCP=%d peak=%d %s", calls.Load(), connections, peak.Load(), s.summary())
	if calls.Load() != 65 || connections != 4 || peak.Load() != 4 || s.opened.Load() != 4 || s.reused.Load() != 61 || s.downloaded.Load() != size {
		t.Fatal("connection or range budget exceeded")
	}
}

func TestIdleConnectionReuse(t *testing.T) {
	t.Parallel()
	data := make([]byte, probeSize+1)
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "file", time.Time{}, bytes.NewReader(data))
	}))
	id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, nil, 200)
	play := b.base + "/play/" + string(id)
	request(t, "HEAD", play, "", nil, 200)
	time.Sleep(21 * time.Second)
	request(t, "GET", play, "", http.Header{"Range": {"bytes=-1"}}, 206)
	s := b.live.Load().source.stats
	if s.opened.Load() != 1 || s.reused.Load() != 1 {
		t.Fatal(s.summary())
	}
}
