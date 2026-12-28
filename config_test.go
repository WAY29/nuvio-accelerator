package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOptionalConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accelerator.conf")
	cfg, err := loadConfig(path)
	if err != nil || cfg != defaults() || cfg.prefetchWindow("") != 64*mib {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("\ufeff# custom settings\r\nthreads = 3 # CDN\r\nchunk-size-mib=32\r\n")
	cfg, err = loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	b := newBridge(cfg)
	defer b.close()
	if b.transport.MaxConnsPerHost != 3 || b.transport.MaxIdleConnsPerHost != 3 || chunkSize(b.prefetchWindow(""), b.threads) != 32*mib {
		t.Fatal("custom downloader limits not applied")
	}
	write("max-prefetch-mib=32")
	cfg, err = loadConfig(path)
	if err != nil || cfg.prefetchWindow("") != 32*mib || cfg.prefetchWindow("67108864") != 16*mib || cfg.prefetchWindow("0") != 0 {
		t.Fatalf("window constraints: %+v %v", cfg, err)
	}
	for _, invalid := range []string{"chunk-size-mib=0", "threads=17", "threads=-1", "max-prefetch-mib=513", "threads=unknown", "threds=2", "chunk-size-mib=65"} {
		write(invalid)
		if _, err := loadConfig(path); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}
