package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var buildID = "dev"

func installedPlayer() string {
	const uninstall = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		k, err := registry.OpenKey(root, uninstall, registry.READ)
		if err != nil {
			continue
		}
		names, _ := k.ReadSubKeyNames(-1)
		k.Close()
		for _, key := range names {
			app, err := registry.OpenKey(root, uninstall+`\`+key, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			name, _, _ := app.GetStringValue("DisplayName")
			location, _, _ := app.GetStringValue("InstallLocation")
			app.Close()
			if name == "Nuvio" && filepath.IsAbs(location) {
				return filepath.Join(location, "Nuvio.exe")
			}
		}
	}
	return filepath.Join(os.Getenv("ProgramFiles"), "Nuvio", "Nuvio.exe")
}

func run(player string, b *bridge) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	player, err = filepath.Abs(player)
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	adapter := filepath.Join(dir, "nuvio-mpv.dll")
	for _, f := range []string{player, adapter} {
		if info, err := os.Stat(f); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("missing file: %s", f)
		}
	}
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listen.Close()
	defer b.close()
	server := http.Server{Handler: b.routes(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	defer server.Close()
	go func() {
		if err := server.Serve(listen); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print("Playback service stopped: ", err)
		}
	}()
	log.Printf("Native streaming (%s): up to %d connections, %d MiB ranges, %d MiB prefetch budget", buildID, b.threads, b.chunkMiB, b.prefetchWindow("")/mib)
	conf := filepath.Join(dir, "mpv.conf")
	if _, err := os.Stat(conf); err != nil {
		log.Printf("No custom mpv.conf; using Nuvio defaults: %v", err)
	} else {
		log.Printf("Main player configuration: %s", conf)
	}
	log.Print("Full playback URLs may contain API keys or tokens. Redact before sharing.")
	log.Printf("Starting %s", player)
	nuvio := exec.Command(player)
	nuvio.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	nuvio.Dir = filepath.Dir(player)
	nuvio.Env = append(os.Environ(), "NUVIO_LIBMPV_PATH="+adapter,
		fmt.Sprintf("NUVIO_ACCELERATOR=%d/%s", listen.Addr().(*net.TCPAddr).Port, b.secret))
	return nuvio.Run()
}

func launch() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cfg, err := loadConfig(filepath.Join(filepath.Dir(self), "accelerator.conf"))
	if err != nil {
		return err
	}
	player := flag.String("nuvio", "", "path to Nuvio.exe (default: detect Windows installation)")
	flag.IntVar(&cfg.threads, "threads", cfg.threads, "maximum parallel video ranges (1-16)")
	flag.Parse()
	if cfg.threads < 1 || cfg.threads > 16 {
		return errors.New("-threads must be between 1 and 16")
	}
	if *player == "" {
		*player = installedPlayer()
	}
	return runTray(*player, cfg)
}

func main() {
	if err := launch(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			// The player already exited. Don't keep a modal dialog running after it.
			os.Exit(exit.ExitCode())
		}
		windows.MessageBox(0, windows.StringToUTF16Ptr(err.Error()), windows.StringToUTF16Ptr(appName), windows.MB_ICONERROR)
		os.Exit(1)
	}
}
