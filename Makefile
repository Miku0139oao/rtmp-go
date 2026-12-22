.PHONY: build-web build-linux build test check clean

BIN_DIR := bin
LDFLAGS := -s -w

# Build the Svelte 5 + Tailwind v4 frontend into internal/api/dist (embedded by go:embed).
build-web:
	cd web && pnpm install --frozen-lockfile && pnpm build

# Cross-compile a single static Linux amd64 binary with the WebUI embedded.
build-linux: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/rtmp-relay-linux-amd64 ./cmd/server

# Build for the host platform (handy for local testing).
build: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/rtmp-relay ./cmd/server

test:
	go test ./... -count=1

check:
	go vet ./...
	cd web && pnpm check

clean:
	rm -rf $(BIN_DIR)
