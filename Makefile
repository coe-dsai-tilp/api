.PHONY: run build test vet fmt check

run:
	APP_ENV=development DEV_AUTH=1 go run ./cmd/api

build:
	go build -o bin/api ./cmd/api

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

# Everything to run before a commit.
check: fmt vet test
