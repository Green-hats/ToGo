# The commands this project is developed with, in one place.
#
#	make test      run every module's tests
#	make check     tests, vet and the frontend's type check
#	make dev       run the desktop app, with live reload
#	make server    run the cloud on :8080; uses server/togo.yaml or server/config.yaml when present
#	make build     package the app

GO ?= go
# bun comes from PATH, from BUN_INSTALL, or from a checkout-local install.
BUN ?= $(shell command -v bun 2>/dev/null || echo "$${BUN_INSTALL:-./.devhome/bun}/bin/bun")

.PHONY: test vet check dev server build tidy

test:
	$(GO) test ./shared/... ./parser/... ./server/... ./app/...

vet:
	$(GO) vet ./shared/... ./parser/... ./server/... ./app/...

check: vet test
	cd app && $(BUN) run typecheck

tidy:
	cd shared && $(GO) mod tidy
	cd parser && $(GO) mod tidy
	cd server && $(GO) mod tidy
	cd app && $(GO) mod tidy

dev:
	cd app && $(BUN) run dev

server:
	cd server && $(GO) run ./cmd/togo-server -addr :8080 -db ./togo.db

build:
	cd app && $(BUN) run build
