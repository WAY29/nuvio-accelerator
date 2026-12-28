//go:build darwin || linux

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func installedPlayer() string {
	if runtime.GOOS == "darwin" {
		const binary = "Applications/Nuvio.app/Contents/MacOS/Nuvio"
		if home, err := os.UserHomeDir(); err == nil && requireFile(filepath.Join(home, binary)) == nil {
			return filepath.Join(home, binary)
		}
		return "/" + binary
	}
	const binary = "/opt/nuvio/bin/Nuvio"
	if requireFile(binary) != nil {
		for _, name := range []string{"Nuvio", "nuvio"} {
			if path, err := exec.LookPath(name); err == nil {
				return path
			}
		}
	}
	return binary
}

func configurePlayer(nuvio *exec.Cmd, dir string) error {
	agent := filepath.Join(dir, "nuvio-agent.jar")
	if err := requireFile(agent); err != nil {
		return err
	}
	// The JVM splits options on whitespace and treats '=' as the agent argument separator.
	if strings.ContainsAny(agent, "=\"\r\n") {
		return fmt.Errorf("unsupported Java agent path: %q", agent)
	}
	options := strings.TrimSpace(os.Getenv("JAVA_TOOL_OPTIONS") + ` "-javaagent:` + agent + `"`)
	nuvio.Env = append(nuvio.Env, "JAVA_TOOL_OPTIONS="+options)
	log.Print("Java Agent: using Nuvio's own mpv settings; mpv.conf is Windows-only")
	return nil
}

func showError(err error) {
	fmt.Fprintln(os.Stderr, appName+":", err)
}
