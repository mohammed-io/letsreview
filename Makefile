.DEFAULT_GOAL := help

build:
	go build -o letsreview .

web-build:
	cd internal/server/web && npm install && npm run build

web-dev:
	cd internal/server/web && npm run dev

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
	rm -f letsreview

help:
	@echo "Usage: make <target>"
	@echo ""
	@echo "Targets:"
	@echo "  build        Build letsreview binary"
	@echo "  web-build    Install web deps and build the embedded SPA (web/dist)"
	@echo "  web-dev      Run the vite dev server with HMR (proxies /api to :55492)"
	@echo "  demo-stack   Regenerate the offline demo stack (web/public/demo.json)"
	@echo "  test         Run all tests"
	@echo "  vet          Run go vet"
	@echo "  clean        Remove built binary"
	@echo "  help         Show this help"
