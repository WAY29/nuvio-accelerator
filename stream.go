package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// v0.2.0's temporary staging path schedules the entire requested range. Give
// it at most a quarter of mpv's forward budget, not the rest of the movie.
func prefetchWindow(header string) int64 {
	const ceiling = 64 << 20
	limit, err := strconv.ParseInt(header, 10, 64)
	if err != nil || limit < 0 {
		return ceiling
	}
	if limit == 0 {
		return 0
	}
	return min(ceiling, max(1, limit/4))
}

func matchesRange(resp *http.Response, interval string, size int64) bool {
	part, ok := strings.CutPrefix(interval, "bytes=")
	return ok && resp.StatusCode == http.StatusPartialContent &&
		resp.Header.Get("Content-Range") == fmt.Sprintf("bytes %s/%d", part, size)
}

var localStreams = mediaTransport()

// mpv sees one ordinary seekable file. Only open the next Hydraria range when
// mpv drains this one. No second media cache is kept by the launcher.
func (b *bridge) stream(p *playback, w http.ResponseWriter, r *http.Request) {
	meta := p.source.initial
	reader := &windowReader{ctx: r.Context(), source: p.source, streamURL: b.hydra.base + "/stream/" + p.task,
		window: p.window, limit: meta.size}
	defer reader.close()
	// Don't start a full prefetch window for a small, bounded player probe.
	if _, end, ok := strings.Cut(r.Header.Get("Range"), "-"); ok && !strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
		if n, err := strconv.ParseInt(end, 10, 64); err == nil && n >= 0 && n < meta.size {
			reader.limit = n + 1
		}
	}
	w.Header().Set("Content-Type", meta.mime)
	http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(reader, 0, meta.size))
}

type windowReader struct {
	ctx           context.Context
	source        *mediaSource
	streamURL     string
	window, limit int64
	body          io.ReadCloser
	pos, end      int64
	direct        bool
}

func (r *windowReader) close() {
	if r.body != nil {
		r.body.Close()
		r.body = nil
	}
}

func (r *windowReader) open(off int64, direct bool) error {
	r.close()
	r.pos = off
	if !direct {
		r.end = off + min(r.window, r.limit-off)
	}
	interval := fmt.Sprintf("bytes=%d-%d", off, r.end-1)
	if !direct {
		req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.streamURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Range", interval)
		resp, err := localStreams.RoundTrip(req)
		if err == nil {
			if matchesRange(resp, interval, r.source.initial.size) {
				r.body = resp.Body
				r.direct = false
				return nil
			}
			resp.Body.Close()
		}
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	log.Printf("Hydraria interrupted at byte %d; using one connection for this window", off)
	resp, err := r.source.fetch(r.ctx, interval)
	if err != nil {
		return err
	}
	r.body = resp.Body
	r.direct = true
	return nil
}

func (r *windowReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) {
		if off >= r.limit {
			return n, io.EOF
		}
		if r.body == nil || off != r.pos || off == r.end {
			if err := r.open(off, false); err != nil {
				return n, err
			}
		}
		chunk := int(min(int64(len(p)-n), r.end-off))
		count, err := io.ReadFull(r.body, p[n:n+chunk])
		n += count
		off += int64(count)
		r.pos = off
		if err != nil {
			if r.direct || r.ctx.Err() != nil {
				return n, err
			}
			if err := r.open(off, true); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}
