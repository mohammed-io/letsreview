.DEFAULT_GOAL := help

build:
	go build -o letsreview .
	go build -o letsreview-append ./cmd/letsreview-append

install:
	go install . ./cmd/letsreview-append

web-build:
	cd internal/server/web && npm install && npm run build

web-dev:
	cd internal/server/web && npm run dev

# Go backend with live reload (needs `air`: go install github.com/air-verse/air@latest).
# Usage: make go-watch REPO=/path/to/repo [ARGS="--addr 127.0.0.1:55599"]
go-watch:
	@command -v air >/dev/null || (echo "air not found: go install github.com/air-verse/air@latest" && exit 1)
	air -- $(ARGS) $(REPO)

demo-stack:
	go run ./scripts/build-demo \
	  -diff diff-example2 \
	  -layers coderabit-change-stack-ui-clone/layers-output.json \
	  -findings coderabit-change-stack-ui-clone/findings-output.json \
	  -out internal/server/web/public/demo.json

test:
	GOCACHE=/private/tmp/letsreview-gocache go test ./...

vet:
	GOCACHE=/private/tmp/letsreview-gocache go vet ./...

clean:
	rm -f letsreview letsreview-append

help:
	@echo "Usage: make <target>"
	@echo ""
	@echo "Targets:"
	@echo "  build        Build letsreview and letsreview-append binaries"
	@echo "  install      go install both binaries into GOPATH/bin"
	@echo "  web-build    Install web deps and build the embedded SPA (web/dist)"
	@echo "  web-dev      Run the vite dev server with HMR on :55491 (proxies /api to :55492)"
	@echo "  go-watch     Rebuild/restart the Go server on .go changes (REPO=<repo> [ARGS=...])"
	@echo "  demo-stack   Regenerate the offline demo stack (web/public/demo.json)"
	@echo "  test         Run all tests"
	@echo "  vet          Run go vet"
	@echo "  clean        Remove built binary"
	@echo "  help         Show this help"
