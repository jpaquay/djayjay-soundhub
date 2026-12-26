BINARY := djayjay
PKG := ./cmd/djayjay
DIST_DIR := dist
GOFLAGS := -trimpath
LDFLAGS := -s -w
DOCKER_IMAGE ?= djayjay-soundhub

.PHONY: all build build-all test fuzz lint run-local docker-cloud docker-full clean

all: build

build:
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY) $(PKG)

build-all:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-linux-amd64 $(PKG)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-linux-arm64 $(PKG)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-darwin-arm64 $(PKG)

test:
	go vet ./...
	go test -race -count=1 ./...

fuzz:
	go test -fuzz=FuzzRedactTokens -fuzztime=5s ./internal/security/...
	go test -fuzz=FuzzSafeRelPath -fuzztime=5s ./internal/security/...
	go test -fuzz=FuzzParseAudioTags -fuzztime=5s ./internal/scanner/...

lint:
	@unformatted="$$(gofmt -l cmd internal)"; \
	if [ -n "$$unformatted" ]; then \
		echo "Unformatted Go files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	go vet ./...
	@if [ -f scripts/verify_frontend.mjs ]; then node scripts/verify_frontend.mjs; fi
	@if [ -f scripts/check_csp_a11y.py ]; then python3 scripts/check_csp_a11y.py; fi

run-local:
	CGO_ENABLED=0 go run $(PKG) --mode=local --listen=127.0.0.1:8888

docker-cloud:
	docker build --target cloud -t $(DOCKER_IMAGE):cloud .

docker-full:
	docker build --target full -t $(DOCKER_IMAGE):full .

clean:
	rm -rf $(DIST_DIR) coverage.out
