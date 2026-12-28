.PHONY: vet test bench demo-book demo-feed demo-toxic-sim demo-hedge sim-report run-server verify-all

vet:
	go vet ./...

test:
	go test -race -cover -v ./...

bench:
	go test -bench=. -benchmem ./internal/orderbook ./internal/rfq ./internal/sor

demo-book:
	go run ./cmd/demo-book

demo-feed:
	go run ./cmd/demo-feed --mode=replay

demo-toxic-sim:
	go run ./cmd/demo-toxic-sim

demo-hedge:
	go run ./cmd/demo-hedge

sim-report:
	go run ./cmd/sim-export
	python3 analytics/generate_report.py

run-server:
	go run ./cmd/rfq-server -addr :8080

verify-all: vet test bench demo-book demo-feed demo-toxic-sim demo-hedge sim-report
