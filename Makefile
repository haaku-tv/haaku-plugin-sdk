export PATH := $(HOME)/.local/bin:$(PATH)

.PHONY: generate lint test check

generate:
	buf generate

lint:
	buf lint

test:
	go test ./...

check: lint test
	gofmt -l . | tee /dev/stderr | wc -l | grep -qx 0
	go vet ./...
