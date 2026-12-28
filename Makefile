.PHONY: vet test bench demo-book demo-feed demo-toxic-sim demo-hedge

vet:
	go vet ./...

test:
	go test -race -cover -v ./...

bench:
	go test -bench=. -benchmem ./...

demo-book:
	go run ./cmd/demo-book

demo-feed:
	go run ./cmd/demo-feed --mode=replay

demo-toxic-sim:
	go run ./cmd/demo-toxic-sim

demo-hedge:
	go run ./cmd/demo-hedge
