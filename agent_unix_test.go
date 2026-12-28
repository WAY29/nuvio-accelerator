//go:build integration && (linux || darwin)

package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJavaAgent(t *testing.T) {
	b := testBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "video.invalid" || r.URL.Path != "/test.mkv" {
			t.Error("wrong upstream URL")
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "test.mkv", time.Time{}, strings.NewReader("0123456789"))
	}))
	dir := filepath.Join(t.TempDir(), "folder with spaces")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	jar, err := os.ReadFile("dist/nuvio-agent.jar")
	if err != nil {
		t.Fatalf("run make dist/nuvio-agent.jar first: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nuvio-agent.jar"), jar, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	files, err := filepath.Glob("agent/test/*.java")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "javac", append([]string{"--release", "25", "-d", dir}, files...)...).CombinedOutput(); err != nil {
		t.Fatalf("javac: %v\n%s", err, out)
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "-Doptions.preserved=true")
	cmd := exec.CommandContext(ctx, "java", "-cp", dir, "com.nuvio.app.features.player.desktop.NativePlayerController")
	cmd.Env = append(os.Environ(), "NUVIO_ACCELERATOR="+strings.TrimPrefix(b.base, "http://127.0.0.1:")+"/"+b.secret)
	if err := configurePlayer(cmd, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("java: %v\n%s", err, out)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.players) != 0 || b.live.Load() != nil {
		t.Fatal("unreleased playback session")
	}
}
