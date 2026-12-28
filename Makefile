CC_WIN := x86_64-w64-mingw32-gcc
WINDRES := x86_64-w64-mingw32-windres
# The tray uses native controls, and all media requests use HTTP/1.1.
BUILD_TAGS := mygo_nowebview,mygo_noinspector,mygo_nodownload,nethttpomithttp2
CFLAGS := -std=c11 -O2 -Wall -Wextra -Werror -s
# Release tags replace the local source fingerprint in the tray log.
VERSION ?= $$(sha256sum $^ | sha256sum | cut -c1-10)

.PHONY: build test package dist/nuvio-accelerator.exe
build: dist/nuvio-accelerator.exe dist/nuvio-mpv.dll dist/mpv.conf dist/accelerator.conf

dist/%.conf: %.conf
	mkdir -p dist
	cp $< $@

icon_windows_amd64.syso: native/accelerator.ico
	printf '1 ICON "%s"\n' $< | $(WINDRES) -J rc -O coff -o $@

dist/nuvio-accelerator.exe: $(filter-out %_test.go,$(wildcard *.go)) go.mod go.sum tray.png icon_windows_amd64.syso Makefile
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags=$(BUILD_TAGS) -trimpath -ldflags="-s -w -H=windowsgui -X main.buildID=$(VERSION)" -o $@ .

dist/nuvio-mpv.dll: native/adapter.c
	mkdir -p dist
	$(CC_WIN) $(CFLAGS) -shared -o $@ $< -lwinhttp

package: build
	mkdir -p .build
	install -m 0644 "$$(go env GOROOT)/LICENSE" dist/Go-LICENSE.txt
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go list -tags=$(BUILD_TAGS) -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' . > .build/modules.txt
	sort -u .build/modules.txt | while read -r name dir; do \
		printf '\n%s\n\n' "$$name"; cat "$$dir/LICENSE" || exit 1; \
	done > dist/Third-Party-Licenses.txt
	rm -f dist/nuvio-accelerator-windows-x64.zip
	zip -9 -q -j dist/nuvio-accelerator-windows-x64.zip dist/nuvio-accelerator.exe dist/nuvio-mpv.dll dist/mpv.conf dist/accelerator.conf dist/Go-LICENSE.txt dist/Third-Party-Licenses.txt README.md

test:
	go test -race ./...
