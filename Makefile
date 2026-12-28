.PHONY: vet test bench demo-book

vet:
	go vet ./...

test:
	go test -race -cover -v ./...

bench:
	go test -bench=. -benchmem ./...

demo-book:
	go run ./cmd/demo-book
