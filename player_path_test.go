package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlayerPathFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), playerPathFile)
	if got, err := loadPlayerPath(path); err != nil || got != "" {
		t.Fatalf("missing path: %q %v", got, err)
	}
	if err := savePlayerPath(path, `C:\Nuvio\Nuvio.exe`); err != nil {
		t.Fatal(err)
	}
	got, err := loadPlayerPath(path)
	if err != nil || got != `C:\Nuvio\Nuvio.exe` {
		t.Fatalf("saved path: %q %v", got, err)
	}
	if err := os.WriteFile(path, []byte("  /opt/nuvio/bin/Nuvio \n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = loadPlayerPath(path)
	if err != nil || got != "/opt/nuvio/bin/Nuvio" {
		t.Fatalf("trimmed path: %q %v", got, err)
	}
}
