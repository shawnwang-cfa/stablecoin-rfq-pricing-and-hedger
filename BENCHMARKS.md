# Microsecond Performance Benchmarks (`v1.0.0`)

Measured on `Intel(R) Xeon(R) CPU @ 2.30GHz` (`linux/amd64`, Go `1.24.3`, `GOMAXPROCS=4`) via:

```bash
go test -bench=. -benchmem ./internal/orderbook ./internal/rfq ./internal/sor
```

## Hot-Path Latency & Memory Allocation Summary

| Component & Operation | Benchmark | Latency (`ns/op`) | Throughput | Allocations |
| :--- | :--- | ---: | ---: | ---: |
| **L2 Venue Snapshot Ingestion & Fee Normalization** | `BenchmarkSnapshotUpdate-4` | **`1.34 µs`** (`1,335 ns`) | `~749,000 updates/sec` | `848 B/op`, `8 allocs` |
| **4-Venue `$1,000,000` Consolidated Sweep (Gas-Aware)** | `BenchmarkConsolidatedSweep1M-4` | **`12.01 µs`** (`12,010 ns`) | `~83,200 sweeps/sec` | `6,448 B/op`, `27 allocs` |
| **Convex Multi-Venue SOR `$5,000,000` Split (`2^k` Gas Opt)** | `BenchmarkSORRoute5M-4` | **`24.60 µs`** (`24,595 ns`) | `~40,600 routes/sec` | `7,664 B/op`, `47 allocs` |
| **End-to-End RFQ Pricing + Avellaneda-Stoikov + Ed25519 Sign** | `BenchmarkRequestSignedQuote-4` | **`48.31 µs`** (`48,313 ns`) | `~20,700 firm quotes/sec` | `1,479 B/op`, `33 allocs` |

## Architectural Notes

- **Zero External Dependencies**: Core Go pricing, order book, WebSocket transport, Ed25519 signing, VPIN/Markout defense, and SOR run purely on Go 1.24 stdlib.
- **Lock Contention Minimization**: Venue L2 snapshots normalize fee-adjusted `NetPrice` and sort outside `ConsolidatedBook`'s write lock; concurrent `Sweep` / `Depth` calls execute under `sync.RWMutex` read locks (verified under `go test -race`).
- **Deterministic Fixed-Point Core**: All hot-path prices and notionals execute in overflow-safe 128-bit `math/bits` integer arithmetic (`1e8` scale).
