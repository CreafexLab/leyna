.PHONY: build vet test e2e integration release demo

build:
	CGO_ENABLED=0 go build -trimpath -o bin/leyna ./cmd/leyna

vet:
	go vet ./...
	test -z "$$(gofmt -l .)"

test: vet
	go test ./internal/...

e2e:
	go test -timeout 300s ./test/e2e/...

integration:
	./test/integration/run.sh

release:
	./scripts/build.sh

demo:
	./scripts/demo.sh
