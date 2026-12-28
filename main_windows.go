package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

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

func configurePlayer(nuvio *exec.Cmd, dir string) error {
	adapter := filepath.Join(dir, "nuvio-mpv.dll")
	if err := requireFile(adapter); err != nil {
		return err
	}
	conf := filepath.Join(dir, "mpv.conf")
	if _, err := os.Stat(conf); err != nil {
		log.Printf("No custom mpv.conf; using Nuvio defaults: %v", err)
	} else {
		log.Printf("Main player configuration: %s", conf)
	}
	nuvio.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	nuvio.Env = append(nuvio.Env, "NUVIO_LIBMPV_PATH="+adapter)
	return nil
}

func showError(err error) {
	windows.MessageBox(0, windows.StringToUTF16Ptr(err.Error()), windows.StringToUTF16Ptr(appName), windows.MB_ICONERROR)
}
