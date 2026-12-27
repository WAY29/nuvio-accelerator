package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const addonURL = "http://addon.invalid/private-key/play"

func TestMediaTransportNegotiatesHTTP1(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	s.StartTLS()
	defer s.Close()
	tr := mediaTransport()
	defer tr.CloseIdleConnections()
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(s.Certificate())
	client := http.Client{Transport: tr, Timeout: 3 * time.Second}
	resp, err := client.Get(s.URL)
	if err != nil {
		t.Fatalf("ALPN offers %v: %v", tr.TLSClientConfig.NextProtos, err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 1 || resp.TLS.NegotiatedProtocol != "http/1.1" {
		t.Fatalf("unexpected protocol: %s, ALPN %q", resp.Proto, resp.TLS.NegotiatedProtocol)
	}
}

func testBridge(t *testing.T, backend string, origin http.Handler) *bridge {
	t.Helper()
	cdn := httptest.NewServer(origin)
	t.Cleanup(cdn.Close)
	tr := mediaTransport()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, cdn.Listener.Addr().String())
	}
	t.Cleanup(tr.CloseIdleConnections)
	b := &bridge{secret: nonce(), hydra: hydraria{backend, defaultThreads}, transport: tr, players: make(map[string]*playback)}
	s := httptest.NewUnstartedServer(b.routes())
	b.base = "http://" + s.Listener.Addr().String()
	s.Start()
	t.Cleanup(s.Close)
	return b
}

func request(t *testing.T, method, target, body string, headers http.Header, status int) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if headers != nil {
		req.Header = headers
	}
	resp, err := control.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s: HTTP %d, want %d, read: %v", method, resp.StatusCode, status, err)
	}
	return data, resp.Header
}

func TestLogsOriginalURLBeforeProbe(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	b := &bridge{secret: nonce(), players: make(map[string]*playback)}
	raw := addonURL + "?token=example%2Bvalue&file=1"
	req := httptest.NewRequest("POST", "/"+b.secret+"/handle", strings.NewReader(raw))
	b.routes().ServeHTTP(httptest.NewRecorder(), req)
	if !strings.Contains(output.String(), `Nuvio URL: "`+raw+`"`) {
		t.Fatalf("missing original URL at registration: %s", &output)
	}
}

func TestPlayback(t *testing.T) {
	var resolutions, tasks atomic.Int32
	deleted := make(chan struct{}, 1)
	created := make(chan string, 2)
	var backendReads atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/tasks":
			tasks.Add(1)
			data, _ := io.ReadAll(r.Body)
			var cfg struct {
				Volumes        [][]string
				Threads        int `json:"max_per_volume"`
				Persist, Cache bool
			}
			if json.Unmarshal(data, &cfg) != nil || len(cfg.Volumes) != 1 || len(cfg.Volumes[0]) != 1 || cfg.Threads != 4 || cfg.Cache || cfg.Persist || bytes.Contains(data, []byte("private")) {
				t.Error("unexpected or sensitive task config")
				w.WriteHeader(400)
				return
			}
			created <- cfg.Volumes[0][0]
			io.WriteString(w, `{"task_id":"task1"}`)
		case "DELETE /api/tasks/task1":
			deleted <- struct{}{}
			w.WriteHeader(204)
		case "GET /stream/task1":
			backendReads.Add(1)
			http.ServeContent(w, r, "movie.mkv", time.Time{}, strings.NewReader("0123456789"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.Close)
	b := testBridge(t, h.URL, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "addon.invalid" {
			resolutions.Add(1)
			if r.Header.Get("Authorization") != "private" {
				t.Error("missing addon header")
			}
			http.Redirect(w, r, "http://cdn.invalid/movie.mkv?sign=private%2Bkey", 302)
			return
		}
		if r.Host != "cdn.invalid" || r.URL.RawQuery != "sign=private%2Bkey" || r.Header.Get("Referer") != "" || r.Header.Get("Authorization") != "" || r.UserAgent() != "Player" {
			t.Error("wrong CDN headers or signed query")
		}
		w.Header().Set("Content-Type", "video/x-matroska")
		http.ServeContent(w, r, "movie.mkv", time.Time{}, strings.NewReader("0123456789"))
	}))
	register := b.base + "/" + b.secret + "/handle"
	request(t, "POST", b.base+"/wrong/handle", addonURL, nil, 404)
	id, _ := request(t, "POST", register, addonURL, http.Header{"X-Mpv-Cache-Bytes": {"16"}}, 200)
	play := b.base + "/play/" + string(id)
	if resolutions.Load() != 0 || len(id) != 32 {
		t.Fatal("registration should do no upstream I/O")
	}
	for range 2 {
		data, _ := request(t, "GET", play, "", http.Header{"Authorization": {"private"}, "User-Agent": {"Player"}}, 200)
		if string(data) != "0123456789" {
			t.Fatal("wrong playback data")
		}
	}
	if backendReads.Load() != 6 {
		t.Fatalf("expected 3 bounded reads per playback, got %d total", backendReads.Load())
	}
	source := <-created
	if !strings.HasPrefix(source, b.base+"/source/") {
		t.Fatal("not a local task")
	}
	request(t, "HEAD", source, "", nil, 200)
	body, headers := request(t, "GET", source, "", http.Header{"Range": {"bytes=3-6"}}, 206)
	if string(body) != "3456" || headers.Get("Content-Range") != "bytes 3-6/10" || resolutions.Load() != 1 || tasks.Load() != 1 {
		t.Fatal("seek or session reuse failed")
	}
	request(t, "DELETE", register, "", nil, 204)
	select {
	case <-deleted:
	case <-time.After(2 * time.Second):
		t.Fatal("task not deleted")
	}
	request(t, "GET", source, "", nil, 404)
}

func TestBypass(t *testing.T) {
	b := testBridge(t, "", http.NotFoundHandler())
	request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, http.Header{"X-Mpv-Cache-Bytes": {"0"}}, 204)
	for _, raw := range []string{"file:///movie.mkv", "edl://foo", "http://127.0.0.1/a", "http://[::1]/a", "http://192.168.0.1/a", "https://cdn.invalid/a.M3U8?key=x", "https://cdn.invalid/a.mpd"} {
		u, _ := url.Parse(raw)
		if candidate(u) {
			t.Errorf("expected bypass: %s", raw)
		}
	}
	for _, code := range []int{200, 403, 206} {
		b := testBridge(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Content-Range", "bytes 0-0/999")
			w.WriteHeader(code)
		}))
		id, _ := request(t, "POST", b.base+"/"+b.secret+"/handle", addonURL, nil, 200)
		_, headers := request(t, "GET", b.base+"/play/"+string(id), "", nil, 307)
		if headers.Get("Location") != addonURL {
			t.Error("did not fall back to original URL")
		}
	}
}

func TestProbeDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		status             int
		contentRange, want string
	}{
		{200, "", "ignored Range"}, {403, "", "HTTP 403"},
		{206, "bytes 0-0/*", "Content-Range"}, {206, "bytes 0-0/42", "unsupported media type"},
	} {
		b := testBridge(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host == "addon.invalid" {
				http.Redirect(w, r, "http://cdn.invalid/file?token=private", 302)
				return
			}
			w.Header().Set("Content-Type", "text/plain; key=private")
			w.Header().Set("Content-Range", tc.contentRange)
			w.WriteHeader(tc.status)
		}))
		_, err := resolve(t.Context(), b.transport, addonURL, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "redirects=1") || strings.Contains(err.Error(), "private") {
			t.Errorf("unexpected diagnostic: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := resolve(ctx, mediaTransport(), addonURL, nil)
	if err == nil || !strings.Contains(err.Error(), "canceled") || strings.Contains(err.Error(), "private") {
		t.Errorf("unexpected canceled diagnostic: %v", err)
	}
}
