CC_WIN := x86_64-w64-mingw32-gcc
CFLAGS := -std=c11 -O2 -Wall -Wextra -Werror -s
HYDRARIA := https://github.com/qy527145/hydraria/releases/download/v0.2.0/hydraria-x86_64-pc-windows-msvc.zip
SHA256 := 80d4333a3dbe784e8aca914a8cdb2e641dbf4fcad90c8ff43531d1d556e2cbda

.PHONY: build test package
build: dist/nuvio-accelerator.exe dist/nuvio-mpv.dll dist/mpv.conf

dist/mpv.conf: mpv.conf
	mkdir -p dist
	cp $< $@

dist/nuvio-accelerator.exe: $(filter-out %_test.go,$(wildcard *.go)) go.mod go.sum
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o $@ .

dist/nuvio-mpv.dll: native/adapter.c
	mkdir -p dist
	$(CC_WIN) $(CFLAGS) -shared -o $@ $< -lwinhttp

.build/hydraria-windows.zip:
	mkdir -p .build
	curl --fail --location --proto '=https' -o $@.part $(HYDRARIA)
	mv $@.part $@

package: build .build/hydraria-windows.zip
	printf '%s  %s\n' $(SHA256) .build/hydraria-windows.zip | sha256sum -c -
	unzip -p .build/hydraria-windows.zip hydraria.exe > dist/hydraria.exe
	unzip -p .build/hydraria-windows.zip LICENSE > dist/Hydraria-LICENSE.txt
	install -m 0644 "$$(go env GOROOT)/LICENSE" dist/Go-LICENSE.txt
	install -m 0644 "$$(go list -m -f '{{.Dir}}' golang.org/x/sys)/LICENSE" dist/x-sys-LICENSE.txt
	zip -q -j dist/nuvio-accelerator-windows-x64.zip dist/nuvio-accelerator.exe dist/nuvio-mpv.dll dist/mpv.conf dist/hydraria.exe dist/Hydraria-LICENSE.txt dist/Go-LICENSE.txt dist/x-sys-LICENSE.txt README.md

test:
	go test -race ./...
