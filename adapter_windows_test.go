//go:build integration

package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use the installed player libraries in a separate, silent process with a local media fixture.
func TestNativeAdapter(t *testing.T) {
	bridgePath := os.Getenv("NUVIO_TEST_BRIDGE")
	if !filepath.IsAbs(bridgePath) {
		t.Fatal("set NUVIO_TEST_BRIDGE to the installed player_bridge.dll")
	}
	if _, err := windows.LoadLibraryEx(bridgePath, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	dll := windows.NewLazyDLL(filepath.Join(filepath.Dir(exe), "nuvio-mpv.dll"))
	if err := dll.Load(); err != nil {
		t.Fatal(err)
	}
	frame := append([]byte("FRAME\n"), make([]byte, 32*32*3/2)...)
	video := append([]byte("YUV4MPEG2 W32 H32 F30:1 Ip A1:1 C420jpeg\n"), bytes.Repeat(frame, 180)...)
	var served atomic.Bool
	backend := startTestHydraria(t)
	b := testBridge(t, backend, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-0" {
			served.Store(true)
		}
		w.Header().Set("Content-Type", "video/x-yuv4mpeg")
		http.ServeContent(w, r, "silent.y4m", time.Time{}, bytes.NewReader(video))
	}))
	t.Setenv("NUVIO_ACCELERATOR", strings.TrimPrefix(b.base, "http://127.0.0.1:")+"/"+b.secret)
	str := func(s string) *byte {
		p, err := windows.BytePtrFromString(s)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	h, _, _ := dll.NewProc("mpv_create").Call()
	if h == 0 {
		t.Fatal("mpv_create failed")
	}
	defer func() {
		dll.NewProc("mpv_terminate_destroy").Call(h)
		assertTasksReleased(t, backend)
	}()
	for k, v := range map[string]string{"config": "no", "vo": "null", "ao": "null", "pause": "yes", "keep-open": "yes", "ytdl": "no", "http-header-fields": "User-Agent: NuvioTest", "demuxer-max-bytes": "150MiB", "stream-lavf-o": "reconnect_on_network_error=1,reconnect_delay_max=15"} {
		if rc, _, _ := dll.NewProc("mpv_set_option_string").Call(h, uintptr(unsafe.Pointer(str(k))), uintptr(unsafe.Pointer(str(v)))); int32(rc) < 0 {
			t.Fatalf("option %s: %d", k, int32(rc))
		}
	}
	wid := int64(1)
	if rc, _, _ := dll.NewProc("mpv_set_option").Call(h, uintptr(unsafe.Pointer(str("wid"))), 4, uintptr(unsafe.Pointer(&wid))); int32(rc) < 0 {
		t.Fatalf("wid: %d", int32(rc))
	}
	if rc, _, _ := dll.NewProc("mpv_initialize").Call(h); int32(rc) < 0 {
		t.Fatalf("initialize: %d", int32(rc))
	}
	for name, values := range map[string][]string{
		"cache": {"yes"}, "cache-secs": {"120.000000"},
		"demuxer-max-bytes": {"838860800"}, "demuxer-max-back-bytes": {"209715200"},
		"stream-lavf-o": {"reconnect=1", "reconnect_on_network_error=1", "reconnect_streamed=1", "reconnect_delay_max=5"},
	} {
		var ptr *byte
		rc, _, _ := dll.NewProc("mpv_get_property").Call(h, uintptr(unsafe.Pointer(str("options/"+name))), 1, uintptr(unsafe.Pointer(&ptr)))
		if int32(rc) < 0 || ptr == nil {
			t.Fatalf("cannot read %s", name)
		}
		value := windows.BytePtrToString(ptr)
		dll.NewProc("mpv_free").Call(uintptr(unsafe.Pointer(ptr)))
		for _, want := range values {
			if !strings.Contains(value, want) {
				t.Errorf("%s: %s, missing %s", name, value, want)
			}
		}
		t.Logf("%s=%s", name, value)
	}
	args := []*byte{str("loadfile"), str(addonURL), str("replace"), str("-1"), str("start=2.0"), nil}
	if rc, _, _ := dll.NewProc("mpv_command").Call(h, uintptr(unsafe.Pointer(&args[0]))); int32(rc) < 0 {
		t.Fatalf("loadfile: %d", int32(rc))
	}
	for range 100 {
		var pos float64
		rc, _, _ := dll.NewProc("mpv_get_property").Call(h, uintptr(unsafe.Pointer(str("time-pos"))), 5, uintptr(unsafe.Pointer(&pos)))
		if int32(rc) >= 0 && pos >= 1.95 && pos <= 2.05 && served.Load() {
			tasks, _ := request(t, "GET", backend+"/api/tasks", "", nil, 200)
			if strings.TrimSpace(string(tasks)) == "[]" {
				t.Fatal("no Hydraria task")
			}
			t.Logf("loaded silent video at %.3f s; installation: %s", pos, installedPlayer())
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatalf("native playback failed; served video: %v", served.Load())
}
