package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestLogHistory(t *testing.T) {
	var logs logBuffer
	redraws := 0
	fmt.Fprintln(&logs, "starting")
	logs.onChange(func() { redraws++ })
	fmt.Fprintln(&logs, `12:00:00 Nuvio URL: "https://addon.invalid/private?token=secret"`)
	fmt.Fprintln(&logs, `12:00:01 CDN URL: "https://cdn.invalid/file?token=secret"`)
	logs.onChange(nil)
	fmt.Fprintln(&logs, "playing")
	full := logs.snapshot()
	if redraws != 2 || !strings.Contains(full, "private?token=secret") || diagnosticLog(full) != "starting\nplaying\n" {
		t.Fatal("live updates, playback link or safe copy incorrect")
	}
	for range 6 {
		fmt.Fprintln(&logs, "Nuvio URL: "+strings.Repeat("x", 60000))
	}
	fmt.Fprintln(&logs, "latest")
	if got := logs.snapshot(); len(got) > logLimit || diagnosticLog(got) != "latest\n" {
		t.Fatal("trimmed log must keep only complete recent lines")
	}
}

func TestConcurrentLogUpdates(t *testing.T) {
	var logs logBuffer
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for range 100 {
				fmt.Fprintln(&logs, "log entry")
				_ = logs.snapshot()
			}
		})
	}
	group.Wait()
	if strings.Count(logs.snapshot(), "log entry\n") != 400 {
		t.Fatal("missing log entries")
	}
}
