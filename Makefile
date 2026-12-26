.PHONY: web-build build test lint check-licenses ci

web-build:
	cd web && npm run build

build: web-build
	CGO_ENABLED=0 go build -o bin/onno ./cmd/onno

test: web-build
	go test -race ./cmd/... ./internal/... ./web

lint:
	golangci-lint run ./cmd/... ./internal/... ./web
	cd web && npm run lint && npm run typecheck

check-licenses:
	node --test scripts/check-licenses.test.mjs
	node scripts/check-licenses.mjs

ci: lint test check-licenses build
