# PiPhotos build and deploy.
#
#   make build                       local binary in bin/
#   make test                        tests with the race detector
#   make pi                          cross-compile for the Pi (32-bit armv7)
#   make pi ARCH=arm64               ... for 64-bit Raspberry Pi OS
#   make deploy PI=pi@192.168.1.50   copy to the Pi and restart the service

BINARY  := piphotos
ARCH    ?= arm
PI      ?=
PORT    ?= 8080
LDFLAGS := -s -w
BUILD   := go build -trimpath -ldflags="$(LDFLAGS)"

ifeq ($(ARCH),arm)
  # 32-bit Raspberry Pi OS. The HEIC decoder has no 32-bit ARM assembly, so
  # build its pure-Go path explicitly.
  PI_ENV  := GOOS=linux GOARCH=arm GOARM=7
  PI_TAGS := -tags noasm
else ifeq ($(ARCH),arm64)
  PI_ENV  := GOOS=linux GOARCH=arm64
  PI_TAGS :=
else
  $(error ARCH must be arm or arm64, got $(ARCH))
endif

PI_BIN := bin/$(BINARY)-linux-$(ARCH)

.PHONY: build run test vet pi deploy release-artifacts logs clean

build:
	$(BUILD) -o bin/$(BINARY) .

run: build
	./bin/$(BINARY) -photos ./photos -cache ./cache

test:
	go test -race ./...

vet:
	go vet ./...

pi:
	CGO_ENABLED=0 $(PI_ENV) $(BUILD) $(PI_TAGS) -o $(PI_BIN) .
	@echo "built $(PI_BIN)"

# First run creates the piphotos user and /var/lib/piphotos. Settings in
# /etc/default/piphotos on the Pi are never overwritten.
deploy: pi
	@test -n "$(PI)" || { echo "usage: make deploy PI=user@host [ARCH=arm64]"; exit 1; }
	scp $(PI_BIN) $(PI):/tmp/$(BINARY)
	scp deploy/piphotos.service $(PI):/tmp/piphotos.service
	ssh $(PI) 'set -e; \
	  id -u piphotos >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/piphotos --shell /usr/sbin/nologin piphotos; \
	  sudo install -d -o piphotos -g piphotos /var/lib/piphotos /var/lib/piphotos/photos /var/lib/piphotos/cache; \
	  sudo install -m 0755 /tmp/$(BINARY) /usr/local/bin/$(BINARY); \
	  sudo install -m 0644 /tmp/piphotos.service /etc/systemd/system/piphotos.service; \
	  rm -f /tmp/$(BINARY) /tmp/piphotos.service; \
	  sudo systemctl daemon-reload; \
	  sudo systemctl enable piphotos >/dev/null; \
	  sudo systemctl restart piphotos'
	@echo "waiting for /healthz ..."
	@ssh $(PI) 'for i in $$(seq 1 30); do \
	  if curl -fsS http://127.0.0.1:$(PORT)/healthz >/dev/null 2>&1; then echo "piphotos is up"; exit 0; fi; sleep 1; done; \
	  echo "piphotos did not become healthy:"; sudo systemctl status --no-pager piphotos; exit 1'

release-artifacts:
	rm -rf dist
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(BUILD) -o dist/$(BINARY)-linux-arm64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(BUILD) -tags noasm -o dist/$(BINARY)-linux-arm .
	cp deploy/piphotos.service deploy/piphotos.env.example deploy/install.sh dist/
	chmod 0755 dist/install.sh
	cd dist && if command -v sha256sum >/dev/null 2>&1; then \
	  sha256sum $(BINARY)-linux-arm64 $(BINARY)-linux-arm piphotos.service piphotos.env.example install.sh > SHA256SUMS; \
	else \
	  shasum -a 256 $(BINARY)-linux-arm64 $(BINARY)-linux-arm piphotos.service piphotos.env.example install.sh > SHA256SUMS; \
	fi
	@echo "built release artifacts in dist/"

logs:
	@test -n "$(PI)" || { echo "usage: make logs PI=user@host"; exit 1; }
	ssh $(PI) 'journalctl -u piphotos -f -n 50'

clean:
	rm -rf bin
