BINARY_NAME := "olifant"
BINARY_PATH := "./" + BINARY_NAME
CMD_PATH := "./cmd/" + BINARY_NAME
VERSION := `git describe --tags --always --dirty 2>/dev/null || echo "dev"`
BUILD_FLAGS := "-ldflags \"-X main.version=" + VERSION + "\""

build:
    @go build {{BUILD_FLAGS}} -o {{BINARY_PATH}} {{CMD_PATH}}

install:
    @go install {{BUILD_FLAGS}} {{CMD_PATH}}

test:
    @go test -race ./...

test-verbose:
    @go test -race -v ./...

test-coverage:
    @go test -coverprofile=coverage.out ./...
    @go tool cover -html=coverage.out -o coverage.html
    @echo "Coverage report generated: coverage.html"

fmt:
    @gofmt -w .

lint:
    @golangci-lint run ./...

check:
    test -z "$(gofmt -l .)"
    just lint
    just test

clean:
    @rm -f {{BINARY_PATH}} coverage.out coverage.html
    @go clean

svu := "go run github.com/caarlos0/svu/v3@v3.4.4"

version:
    @echo "Current: $({{svu}} current)"
    @echo "Next:    $({{svu}} next --v0)"
