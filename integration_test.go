//go:build integration

package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startTestHydraria(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	dir := t.TempDir()
	cmd := exec.Command(os.Getenv("HYDRARIA_BIN"), "--bind", addr, "--cache-dir", filepath.Join(dir, "cache"), "--state-file", filepath.Join(dir, "tasks.json"))
	cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1,localhost,::1")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	backend := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for {
		if r, err := control.Get(backend + "/healthz"); err == nil {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Hydraria startup timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return backend
}

func TestHydraria(t *testing.T) {
	backend := startTestHydraria(t)
	data := bytes.Repeat([]byte("0123456789abcdefg"), 2<<20)
	var redirects, active, peak atomic.Int32
	var outage atomic.Bool
	b := testBridge(t, backend, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "addon.invalid" {
			redirects.Add(1)
			http.Redirect(w, r, "http://cdn.invalid/video?token=private", 302)
			return
		}
		if r.Method == "GET" && r.Header.Get("Range") != "bytes=0-0" {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			time.Sleep(35 * time.Millisecond)
			if !outage.Swap(true) {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "video.mp4", time.Time{}, bytes.NewReader(data))
	}))
	register := b.base + "/" + b.secret + "/1"
	// A 64 MiB mpv cache forces multiple 16 MiB windows for this fixture.
	token, _ := request(t, "POST", register, addonURL, http.Header{"X-Mpv-Cache-Bytes": {"67108864"}}, 200)
	stream := b.base + "/play/" + string(token)
	client := http.Client{Timeout: 15 * time.Second}
	for _, part := range []struct {
		interval string
		want     []byte
	}{{"bytes=0-", data}, {"bytes=17999999-18000018", data[17999999:18000019]}} {
		req, _ := http.NewRequest("GET", stream, nil)
		req.Header.Set("Range", part.interval)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 206 || !bytes.Equal(got, part.want) {
			t.Fatalf("%s: HTTP %d, %d bytes, %v", part.interval, resp.StatusCode, len(got), err)
		}
	}
	t.Logf("peak concurrent ranges: %d, addon visits: %d", peak.Load(), redirects.Load())
	if peak.Load() < 2 || peak.Load() > defaultThreads || redirects.Load() != 2 {
		t.Fatal("expected parallel reads, initial resolution and one refresh after 502")
	}
	dashboard, _ := request(t, "GET", backend+"/api/tasks", "", nil, 200)
	if bytes.Contains(dashboard, []byte("private")) || bytes.Contains(dashboard, []byte(".invalid")) {
		t.Fatal("sensitive information in dashboard")
	}
	request(t, "DELETE", register, "", nil, 204)
	assertTasksReleased(t, backend)
}

func assertTasksReleased(t *testing.T, backend string) {
	t.Helper()
	for range 50 {
		body, _ := request(t, "GET", backend+"/api/tasks", "", nil, 200)
		if strings.TrimSpace(string(body)) == "[]" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("task not released")
}
