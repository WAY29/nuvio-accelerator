package main

import (
	"context"
	"sync"
)

const mib = 1 << 20

func chunkSize(window int64, threads int) int64 {
	return max(1, window/int64(threads))
}

type block struct {
	start         int64
	data          []byte
	filled        int
	done, discard bool
	err           error
	cancel        context.CancelFunc
}

func (b *block) end() int64 { return b.start + int64(len(b.data)) }

// A playback owns a small fixed set of slots. Each worker writes only beyond
// its published prefix; readers copy that prefix under mu before a slot moves.
type prefetcher struct {
	ctx           context.Context
	source        *mediaSource
	chunk, window int64
	mu            sync.Mutex
	ready         *sync.Cond
	blocks        []*block
	free          [][]byte
	owner         uint64
	position      int64
}

func newPrefetcher(ctx context.Context, s *mediaSource, window int64) *prefetcher {
	chunk := chunkSize(window, s.max)
	slots := min(s.max, int(window/chunk))
	// Adopt the probe as the first slot instead of fetching it again.
	head := s.initial.head
	s.initial.head = nil
	p := &prefetcher{ctx: ctx, source: s, chunk: chunk, window: window, free: make([][]byte, slots-1, slots),
		blocks: []*block{{data: head, filled: len(head), done: true}}}
	p.ready = sync.NewCond(&p.mu)
	return p
}

func (p *prefetcher) start(start, length int64) {
	i := len(p.free) - 1
	buf := p.free[i]
	p.free[i] = nil
	p.free = p.free[:i]
	if int64(cap(buf)) < length {
		buf = make([]byte, length)
	}
	ctx, cancel := context.WithCancel(p.ctx)
	b := &block{start: start, data: buf[:length], cancel: cancel}
	p.blocks = append(p.blocks, b)
	go func() {
		defer cancel()
		err := p.source.download(ctx, start, b.data, func(n int) {
			p.mu.Lock()
			b.filled = n
			p.ready.Broadcast()
			p.mu.Unlock()
		})
		p.mu.Lock()
		b.err, b.done = err, true
		if b.discard {
			p.free = append(p.free, b.data)
		}
		p.ready.Broadcast()
		p.mu.Unlock()
	}()
}

func (p *prefetcher) dropFirst() {
	b := p.blocks[0]
	p.blocks[0] = nil
	p.blocks = p.blocks[1:]
	if b.done {
		p.free = append(p.free, b.data)
	} else {
		// A seek must not recycle memory while the old worker is still writing.
		b.discard = true
		if b.filled < len(b.data) {
			b.cancel()
		}
	}
}

// Only the consuming reader advances the window. Completing a fast out-of-order
// request cannot start more downloads while mpv is paused or its cache is full.
func (p *prefetcher) advance(off, limit, continuous int64) *block {
	for len(p.blocks) > 0 && (off < p.blocks[0].start || off >= p.blocks[0].end()) {
		p.dropFirst()
	}
	depth := min(int64(p.source.capacity()), 1+continuous/mib)
	start := off
	if n := len(p.blocks); n > 0 {
		start = p.blocks[n-1].end()
	}
	for int64(len(p.blocks)) < depth && len(p.free) > 0 && start < limit {
		length := min(p.chunk, limit-start)
		if continuous == 0 && len(p.blocks) == 0 {
			length = min(length, probeSize)
		}
		p.start(start, length)
		start += length
	}
	if len(p.blocks) == 0 {
		return nil
	} // Waiting for a canceled worker to return its slot.
	return p.blocks[0]
}

func (p *prefetcher) find(off int64) *block {
	for _, b := range p.blocks {
		if off >= b.start && off < b.end() {
			return b
		}
	}
	return nil
}
