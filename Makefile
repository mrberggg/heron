PREFIX ?= $(HOME)/.local

.PHONY: build install test check

build:
	go build -o bin/heron ./cmd/heron

install:
	go build -o $(PREFIX)/bin/heron ./cmd/heron

test:
	go test ./...

check:
	gofmt -l . | (! grep .)
	go vet ./...
	go test ./...
