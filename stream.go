package main

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ServeContent handles range validation, suffixes, HEAD, 416 and HTTP framing.
// We only need a bound on speculative reads for a single short player request.
func readLimit(header string, size int64) int64 {
	part, ok := strings.CutPrefix(header, "bytes=")
	left, right, dash := strings.Cut(part, "-")
	if !ok || !dash || strings.TrimSpace(left) == "" || strings.Contains(part, ",") {
		return size
	}
	b, err := strconv.ParseInt(strings.TrimSpace(right), 10, 64)
	if err == nil && b >= 0 && b < size {
		return b + 1
	}
	return size
}

func (p *prefetcher) serve(w http.ResponseWriter, r *http.Request) {
	meta := p.source.initial
	reader := &windowReader{p: p, ctx: r.Context(), limit: meta.size}
	// We expose neither ETag nor modtime, so If-Range always selects the full file.
	if r.Header.Get("If-Range") == "" {
		reader.limit = readLimit(r.Header.Get("Range"), meta.size)
	}
	defer context.AfterFunc(r.Context(), func() {
		p.mu.Lock()
		p.ready.Broadcast()
		p.mu.Unlock()
	})()
	w.Header().Set("Content-Type", meta.mime)
	http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(reader, 0, meta.size))
}

type windowReader struct {
	p                       *prefetcher
	ctx                     context.Context
	limit, next, continuous int64
	id                      uint64
	side                    bool
	probe                   *block
}

func (r *windowReader) ReadAt(dst []byte, off int64) (int, error) {
	p := r.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if off != r.next {
		// A multipart response can jump from a tail probe back to the file head.
		r.continuous = 0
		r.side = false
		r.probe = nil
	}
	if !r.side && r.id == 0 {
		// Use the actual offset chosen by ServeContent, including suffix ranges.
		r.side = r.limit-off <= min(probeSize, p.chunk)
		if !r.side {
			p.owner++
			r.id = p.owner
			p.ready.Broadcast()
		}
	}
	n := 0
	for n < len(dst) {
		if r.ctx.Err() != nil || p.ctx.Err() != nil || (!r.side && r.id != p.owner) {
			return n, context.Canceled
		}
		if off >= r.limit {
			return n, io.EOF
		}
		var b *block
		if r.side {
			// A short index lookup must not evict the playhead or fan out to four ranges.
			b = r.probe
			if b == nil {
				b = p.find(off)
			}
			if b == nil {
				data := make([]byte, r.limit-off)
				p.mu.Unlock()
				err := p.source.download(r.ctx, off, data, nil)
				p.mu.Lock()
				if err != nil {
					return n, err
				}
				b = &block{start: off, data: data, filled: len(data)}
				r.probe = b
			}
		} else {
			b = p.advance(off, r.limit, r.continuous)
		}
		if b != nil {
			i := int(off - b.start)
			if i < b.filled {
				m := copy(dst[n:], b.data[i:b.filled])
				n += m
				off += int64(m)
				r.continuous += int64(m)
				r.next = off
				if !r.side {
					p.position = off
				}
				continue
			}
			if b.err != nil {
				if !r.side {
					p.dropFirst()
				}
				return n, b.err
			}
		}
		p.ready.Wait()
	}
	return n, nil
}
