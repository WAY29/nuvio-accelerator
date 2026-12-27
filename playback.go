package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// HTTP/2 would put all of Hydraria's parallel reads back on one TCP connection.
func mediaTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// Clone can retain the default transport's h2 ALPN offer even with HTTP/2 disabled.
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	t.Proxy = nil
	t.DisableCompression = true
	t.MaxIdleConnsPerHost = 16
	t.ResponseHeaderTimeout = 15 * time.Second
	dialer := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return idleConn{conn}, nil
	}
	return t
}

// A range can take minutes on a slow link. Only time out a lack of progress.
type idleConn struct{ net.Conn }

func (c idleConn) Read(buf []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Read(buf)
}

func candidate(u *url.URL) bool {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	ip := net.ParseIP(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || ip.IsLoopback() || ip.IsUnspecified() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return false
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".m3u8", ".m3u", ".mpd":
		return false
	}
	return true
}

// url.Error contains the entire signed URL. Never write it to the console.
func networkFailure(err error) string {
	var request *url.Error
	if errors.As(err, &request) {
		err = request.Err
	}
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return "player canceled request"
	case errors.As(err, &dns):
		return "DNS lookup failed"
	case errors.As(err, &cert):
		return "TLS certificate verification failed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, http.ErrSchemeMismatch):
		return "received plain HTTP on an HTTPS connection"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "truncated HTTP response"
	case errors.As(err, &op):
		return "network " + op.Op + " failed"
	case errors.Is(err, io.EOF):
		return "upstream closed connection"
	}
	// Some net/http errors include a Location URL or header value after the reason.
	for _, reason := range []string{
		"failed to parse Location header", "malformed HTTP response", "malformed HTTP status code",
		"malformed HTTP version", "malformed MIME header", "invalid header field", "invalid Content-Length",
		"TLS handshake timeout", "tls: first record does not look like a TLS handshake",
	} {
		if strings.Contains(err.Error(), reason) {
			return reason
		}
	}
	return fmt.Sprintf("HTTP transport error (%T)", err)
}

var mediaType = regexp.MustCompile(`^[a-z0-9.+_-]{1,24}/[a-z0-9.+_-]{1,48}$`)

type mediaTarget struct {
	url        string
	headers    http.Header
	size       int64
	mime, etag string
}

// Resolve the addon's redirects once. Only return errors safe to log: no URLs,
// query strings, cookies, raw network errors or redirect locations.
func resolve(ctx context.Context, transport http.RoundTripper, original string, headers http.Header) (*mediaTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, original, nil)
	if err != nil {
		return nil, errors.New("invalid playback URL")
	}
	for _, name := range []string{"User-Agent", "Referer", "Origin", "Authorization", "Cookie", "Accept"} {
		if value := headers.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("Accept-Encoding", "identity")
	redirects := 0
	client := http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 8 || !candidate(next.URL) {
			return http.ErrUseLastResponse
		}
		redirects++
		// A generated Referer could contain the addon's API key in its path.
		next.Header.Del("Referer")
		if next.URL.Host != via[0].URL.Host || next.URL.Scheme != via[0].URL.Scheme {
			next.Header.Del("Authorization")
			next.Header.Del("Cookie")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s (redirects=%d)", networkFailure(err), redirects)
	}
	defer resp.Body.Close()
	mime := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if mime != "" && !mediaType.MatchString(mime) {
		mime = "invalid"
	}
	fail := func(reason string) (*mediaTarget, error) {
		return nil, fmt.Errorf("%s (HTTP %d, redirects=%d, type=%s)", reason, resp.StatusCode, redirects, mime)
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return fail("server ignored Range")
	case resp.StatusCode/100 == 3:
		return fail("redirect stopped or unsupported target")
	case resp.StatusCode != http.StatusPartialContent:
		return fail("upstream rejected probe")
	}
	total, ranged := strings.CutPrefix(resp.Header.Get("Content-Range"), "bytes 0-0/")
	size, sizeErr := strconv.ParseInt(total, 10, 64)
	if !ranged || sizeErr != nil || size <= 0 {
		return fail("missing or unexpected Content-Range")
	}
	if !(strings.HasPrefix(mime, "video/") || mime == "application/octet-stream" || mime == "application/x-matroska" || mime == "") {
		return fail("unsupported media type")
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	return &mediaTarget{url: resp.Request.URL.String(), headers: resp.Request.Header.Clone(), size: size, mime: mime, etag: resp.Header.Get("ETag")}, nil
}

type playback struct {
	url, token string
	mu         sync.Mutex
	closed     bool
	task       string
	source     *mediaSource
	window     int64
}

type bridge struct {
	base, secret string
	hydra        hydraria
	transport    http.RoundTripper
	mu           sync.Mutex
	players      map[string]*playback
}

func (b *bridge) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /"+b.secret+"/{handle}", b.register)
	mux.HandleFunc("DELETE /"+b.secret+"/{handle}", b.register)
	mux.HandleFunc("GET /play/{token}", b.play)
	mux.HandleFunc("GET /source/{token}", b.serveOrigin)
	return mux
}

// This local hand-off must be quick: it runs synchronously inside mpv_command.
// Network work starts only when libmpv reads the returned playback URL.
func (b *bridge) register(w http.ResponseWriter, r *http.Request) {
	var next *playback
	if r.Method == http.MethodPost {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			log.Print("Direct playback: unreadable or oversized Nuvio URL")
		} else {
			raw := string(data)
			log.Printf("Nuvio URL: %q", raw)
			window := prefetchWindow(r.Header.Get("X-Mpv-Cache-Bytes"))
			if u, err := url.Parse(raw); err == nil && candidate(u) && window > 0 {
				next = &playback{url: raw, token: nonce(), window: window}
			} else {
				log.Print("Direct playback: cache disabled, local, playlist or unsupported URL")
			}
		}
	}
	handle := r.PathValue("handle")
	b.mu.Lock()
	old := b.players[handle]
	delete(b.players, handle)
	if next != nil {
		b.players[handle] = next
	}
	b.mu.Unlock()
	if old != nil {
		go b.release(old)
	}
	if next == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	io.WriteString(w, next.token)
}

func (b *bridge) release(p *playback) {
	p.mu.Lock()
	p.closed = true
	id := p.task
	p.mu.Unlock()
	if id != "" {
		if err := b.hydra.remove(id); err != nil {
			log.Print("Hydraria task cleanup failed")
		}
	}
}

func (b *bridge) lookup(r *http.Request) *playback {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.players {
		if p.token == r.PathValue("token") {
			return p
		}
	}
	return nil
}

func (b *bridge) play(w http.ResponseWriter, r *http.Request) {
	p := b.lookup(r)
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if !b.prepare(p, w, r) {
		return
	}
	b.stream(p, w, r)
}

func (b *bridge) prepare(p *playback, w http.ResponseWriter, r *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		http.NotFound(w, r)
		return false
	}
	if p.task == "" {
		start := time.Now()
		target, err := resolve(r.Context(), b.transport, p.url, r.Header)
		if err != nil {
			log.Printf("Direct playback: %v after %dms", err, time.Since(start).Milliseconds())
			http.Redirect(w, r, p.url, http.StatusTemporaryRedirect)
			return false
		}
		p.source = &mediaSource{original: p.url, headers: r.Header.Clone(), transport: b.transport, initial: target, current: target}
		p.task, err = b.hydra.create(r.Context(), b.base+"/source/"+p.token)
		if err != nil {
			log.Print("Direct playback: Hydraria unavailable")
			http.Redirect(w, r, p.url, http.StatusTemporaryRedirect)
			return false
		}
		log.Printf("Accelerated playback: up to %d parallel ranges, Hydraria window %d MiB", b.hydra.threads, p.window>>20)
	}
	return true
}

func (b *bridge) serveOrigin(w http.ResponseWriter, r *http.Request) {
	p := b.lookup(r)
	if p == nil {
		http.NotFound(w, r)
		return
	}
	p.mu.Lock()
	source := p.source
	p.mu.Unlock()
	if source == nil {
		http.NotFound(w, r)
		return
	}
	source.ServeHTTP(w, r)
}
