package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"sync/atomic"
	"time"
)

const probeSize = 256 << 10

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Share this pool across probes, redirects, range reads and seeks.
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
	t.IdleConnTimeout = 120 * time.Second
	t.ResponseHeaderTimeout = 15 * time.Second
	dialer := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = dialer.DialContext
	return t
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
	url         string
	headers     http.Header
	size        int64
	mime, etag  string
	head        []byte
	fingerprint [32]byte
}

// Resolve the addon's redirects once. Only return errors safe to log: no URLs,
// query strings, cookies, raw network errors or redirect locations.
func resolve(ctx context.Context, transport http.RoundTripper, original string, headers http.Header, length int64) (*mediaTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, original, nil)
	if err != nil {
		return nil, errors.New("invalid playback URL")
	}
	for _, name := range []string{"User-Agent", "Referer", "Origin", "Authorization", "Cookie", "Accept"} {
		if value := headers.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", length-1))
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
	part, total, ranged := strings.Cut(resp.Header.Get("Content-Range"), "/")
	size, sizeErr := strconv.ParseInt(total, 10, 64)
	length = min(length, size)
	if !ranged || sizeErr != nil || size <= 0 || part != fmt.Sprintf("bytes 0-%d", length-1) {
		return fail("missing or unexpected Content-Range")
	}
	if !(strings.HasPrefix(mime, "video/") || mime == "application/octet-stream" || mime == "application/x-matroska" || mime == "") {
		return fail("unsupported media type")
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	// Consume the complete probe for connection reuse and feed it to the player.
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return fail("encoded probe")
	}
	head := make([]byte, length)
	if _, err = io.ReadFull(resp.Body, head); err != nil || !atEOF(resp.Body) {
		return fail("invalid probe length")
	}
	return &mediaTarget{url: resp.Request.URL.String(), headers: resp.Request.Header.Clone(), size: size, mime: mime, etag: resp.Header.Get("ETag"), head: head, fingerprint: sha256.Sum256(head)}, nil
}

func atEOF(body io.Reader) bool {
	var extra [1]byte
	n, err := body.Read(extra[:])
	return n == 0 && err == io.EOF
}

type playback struct {
	url, token string
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	reader     *prefetcher
	window     int64
}

type bridge struct {
	streamConfig
	secret    string
	transport *http.Transport
	live      atomic.Pointer[prefetcher]
	mu        sync.Mutex
	players   map[string]*playback
}

func newBridge(cfg streamConfig) *bridge {
	tr := mediaTransport()
	tr.MaxConnsPerHost = cfg.threads
	tr.MaxIdleConnsPerHost = cfg.threads
	return &bridge{streamConfig: cfg, secret: nonce(), transport: tr, players: make(map[string]*playback)}
}

func (b *bridge) close() {
	b.mu.Lock()
	for _, p := range b.players {
		p.cancel()
	}
	clear(b.players)
	b.live.Store(nil)
	b.mu.Unlock()
	b.transport.CloseIdleConnections()
}

func (b *bridge) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /"+b.secret+"/{handle}", b.register)
	mux.HandleFunc("DELETE /"+b.secret+"/{handle}", b.register)
	mux.HandleFunc("GET /play/{token}", b.play)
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
			window := b.prefetchWindow(r.Header.Get("X-Mpv-Cache-Bytes"))
			if u, err := url.Parse(raw); err == nil && candidate(u) && window > 0 {
				next = &playback{url: raw, token: nonce(), window: window}
				next.ctx, next.cancel = context.WithCancel(context.Background())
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
		old.cancel()
		old.mu.Lock()
		if old.reader != nil {
			b.live.CompareAndSwap(old.reader, nil)
			log.Print("Playback stopped; ", old.reader.source.stats.summary())
		}
		old.mu.Unlock()
	}
	if next == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	io.WriteString(w, next.token)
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
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(p.ctx, cancel)()
	r = r.WithContext(ctx)
	p.mu.Lock()
	if p.reader == nil && p.ctx.Err() == nil {
		start := time.Now()
		stats := &streamStats{}
		tr := trackedTransport{b.transport, stats}
		target, err := resolve(ctx, tr, p.url, r.Header, min(probeSize, chunkSize(p.window, b.threads)))
		if err != nil {
			p.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			log.Printf("Direct playback: %v after %dms", err, time.Since(start).Milliseconds())
			http.Redirect(w, r, p.url, http.StatusTemporaryRedirect)
			return
		}
		s := newSource(p.url, r.Header, tr, target, b.threads, stats)
		p.reader = newPrefetcher(p.ctx, s, p.window)
		b.live.Store(p.reader)
		log.Printf("Accelerated playback: up to %d parallel ranges, %.1f MiB per range, %.1f MiB window", b.threads, float64(p.reader.chunk)/mib, float64(p.window)/mib)
	}
	reader := p.reader
	p.mu.Unlock()
	if reader != nil && ctx.Err() == nil {
		reader.serve(w, r)
	}
}
