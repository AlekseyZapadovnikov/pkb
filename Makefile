.PHONY: build generate-mocks

build:
	go build -tags sqlite_fts5 -o pkb_bin ./cmd/pkb

test:
	go test ./...

generate-mocks:
	go generate ./internal/usecase/service
