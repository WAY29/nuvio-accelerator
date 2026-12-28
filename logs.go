package main

import (
	"strings"
	"sync"
)

// Keep the most recent logs in memory, including while the window is closed.
const logLimit = 256 << 10

type logBuffer struct {
	mu     sync.Mutex
	text   strings.Builder
	redraw func()
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.text.Write(p)
	if l.text.Len() > logLimit {
		// Drop old entries in batches and never start in the middle of a URL.
		_, tail, _ := strings.Cut(l.text.String()[l.text.Len()-logLimit/2:], "\n")
		l.text.Reset()
		l.text.WriteString(tail)
	}
	redraw := l.redraw
	l.mu.Unlock()
	if redraw != nil {
		redraw()
	}
	return len(p), nil
}

func (l *logBuffer) snapshot() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *logBuffer) onChange(redraw func()) {
	l.mu.Lock()
	l.redraw = redraw
	l.mu.Unlock()
}

func diagnosticLog(text string) string {
	var out strings.Builder
	for line := range strings.Lines(text) {
		if !strings.Contains(line, "Nuvio URL:") && !strings.Contains(line, "CDN URL:") {
			out.WriteString(line)
		}
	}
	return out.String()
}
