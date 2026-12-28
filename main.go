package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var buildID = "dev"

const playerPathFile = "nuvio-path.txt"

func requireFile(path string) error {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("missing file: %s", path)
	}
	return nil
}

func run(player, dir string, b *bridge) error {
	return runContext(context.Background(), player, dir, b)
}

func runContext(ctx context.Context, player, dir string, b *bridge) error {
	player, err := filepath.Abs(player)
	if err != nil {
		return err
	}
	if err := requireFile(player); err != nil {
		return err
	}
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listen.Close()
	defer b.close()
	nuvio := exec.CommandContext(ctx, player)
	nuvio.Dir = filepath.Dir(player)
	nuvio.Env = append(os.Environ(), fmt.Sprintf("NUVIO_ACCELERATOR=%d/%s", listen.Addr().(*net.TCPAddr).Port, b.secret))
	log.Printf("Native streaming (%s): up to %d connections, %d MiB ranges, %d MiB prefetch budget", buildID, b.threads, b.chunkMiB, b.prefetchWindow("")/mib)
	if err := configurePlayer(nuvio, dir); err != nil {
		return err
	}
	server := http.Server{Handler: b.routes(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	defer server.Close()
	go func() {
		if err := server.Serve(listen); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print("Playback service stopped: ", err)
		}
	}()
	log.Print("Full playback URLs may contain API keys or tokens. Redact before sharing.")
	log.Printf("Starting %s", player)
	return nuvio.Run()
}

func loadPlayerPath(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func savePlayerPath(path, player string) error {
	return os.WriteFile(path, []byte(player+"\n"), 0o600)
}

func launch() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	cfg, err := loadConfig(filepath.Join(dir, "accelerator.conf"))
	if err != nil {
		return err
	}
	player := flag.String("nuvio", "", "path to the Nuvio executable (default: auto-detect)")
	flag.IntVar(&cfg.threads, "threads", cfg.threads, "maximum parallel video ranges (1-16)")
	flag.Parse()
	if cfg.threads < 1 || cfg.threads > 16 {
		return errors.New("-threads must be between 1 and 16")
	}
	if *player == "" {
		*player, err = loadPlayerPath(filepath.Join(dir, playerPathFile))
		if err != nil {
			return err
		}
		if *player == "" {
			*player = installedPlayer()
		}
	}
	return runTray(*player, dir, cfg)
}

func main() {
	if err := launch(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			// The player already exited. Don't keep a modal dialog running after it.
			os.Exit(exit.ExitCode())
		}
		showError(err)
		os.Exit(1)
	}
}
