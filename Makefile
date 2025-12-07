.PHONY: fmt vet run

install: build
	mkdir -p "$(HOME)/.local/bin/"
	cp cook "$(HOME)/.local/bin/"

build:
	go build -o cook main.go

fmt:
	go fmt ./...

vet: fmt
	go vet ./...

run: vet
	go run main.go
