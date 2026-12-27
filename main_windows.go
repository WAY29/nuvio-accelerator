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
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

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

// Only Hydraria belongs to this job. Closing the launcher must not kill Nuvio.
func watchChild(pid int) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err == nil {
		var process windows.Handle
		process, err = windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
		if err == nil {
			err = windows.AssignProcessToJobObject(job, process)
			windows.CloseHandle(process)
		}
	}
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func run(player string, threads int) error {
	if threads < 1 || threads > 16 {
		return errors.New("-threads must be between 1 and 16")
	}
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
	backend := filepath.Join(dir, "hydraria.exe")
	for _, f := range []string{player, adapter, backend} {
		if info, err := os.Stat(f); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("missing file: %s", f)
		}
	}
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listen.Close()
	work, err := os.MkdirTemp("", "nuvio-accelerator-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	// Hydraria 0.2.0 constructs stream URLs from --bind, so :0 is not usable.
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := reservation.Addr().String()
	reservation.Close()
	h := hydraria{base: "http://" + addr, threads: threads}
	child := exec.Command(backend, "--bind", addr, "--state-file", filepath.Join(work, "tasks.json"), "--cache-dir", filepath.Join(work, "cache"))
	child.Dir = work
	// Hydraria only reads from the local bridge, never from a public origin.
	child.Env = append(os.Environ(), "NO_PROXY=127.0.0.1,localhost,::1")
	if err := child.Start(); err != nil {
		return err
	}
	job, err := watchChild(child.Process.Pid)
	if err != nil {
		child.Process.Kill()
		child.Wait()
		return err
	}
	defer func() { windows.CloseHandle(job); child.Wait() }()
	deadline := time.Now().Add(6 * time.Second)
	for {
		resp, err := control.Get(h.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			return errors.New("Hydraria did not start")
		}
		time.Sleep(80 * time.Millisecond)
	}
	transport := mediaTransport()
	transport.MaxConnsPerHost = threads // Also cap overlapping seeks and recovery reads.
	b := &bridge{base: "http://" + listen.Addr().String(), secret: nonce(), hydra: h,
		transport: transport, players: make(map[string]*playback)}
	server := http.Server{Handler: b.routes(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	defer server.Close()
	go func() {
		if err := server.Serve(listen); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print("Playback service stopped: ", err)
		}
	}()
	log.Printf("Hydraria: %s (%d connections)", h.base, threads)
	conf := filepath.Join(dir, "mpv.conf")
	if _, err := os.Stat(conf); err != nil {
		log.Printf("No custom mpv.conf; using Nuvio defaults: %v", err)
	} else {
		log.Printf("Main player configuration: %s", conf)
	}
	log.Print("Full playback URLs may contain API keys or tokens. Redact before sharing.")
	log.Printf("Starting %s. Keep this window open until Nuvio exits.", player)
	nuvio := exec.Command(player)
	nuvio.Dir = filepath.Dir(player)
	nuvio.Env = append(os.Environ(), "NUVIO_LIBMPV_PATH="+adapter,
		fmt.Sprintf("NUVIO_ACCELERATOR=%d/%s", listen.Addr().(*net.TCPAddr).Port, b.secret))
	return nuvio.Run()
}

func main() {
	player := flag.String("nuvio", "", "path to Nuvio.exe (default: detect Windows installation)")
	threads := flag.Int("threads", defaultThreads, "parallel ranges per file (1-16)")
	flag.Parse()
	if *player == "" {
		*player = installedPlayer()
	}
	if err := run(*player, *threads); err != nil {
		log.Fatal(err)
	}
}
