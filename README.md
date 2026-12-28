# stablecoin-rfq-pricing-and-hedger

[![CI](https://github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/actions/workflows/ci.yml/badge.svg)](https://github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/actions/workflows/ci.yml)
![Go 1.24](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)
![Release](https://img.shields.io/badge/version-v0.1.0-blue)

An **institutional stablecoin & multi-currency FX OTC RFQ auto-quoting, toxic-flow defense, and cross-venue inventory hedging engine** covering `USD / RLUSD / USDC / EURC / CAD` liquidity corridors—modeled on investment-bank e-FX / digital-asset OTC trading desks (Circle Mint Partners, Ripple Liquidity Hub, Galaxy / FalconX institutional desks).

Built with **Go 1.24 (zero external dependencies in core)** for deterministic microsecond-scale L2 aggregation, quoting, and hedging, paired with **Python 3.12** quantitative stress-test & PnL attribution analytics across 6 versioned milestones (`v0.1.0` → `v1.0.0`).

---

## Architecture

```mermaid
flowchart LR
    CEX["CEX CLOBs\n(Coinbase · Kraken)"] --> Book["Consolidated L2 Book\n(Fee-Adjusted · Staleness Guard)"]
    XRPL["XRPL Native CLOB\n(IOU Order Book)"] --> Book
    AMM["Ethereum AMMs\n(Curve StableSwap · Uniswap v3)"] --> Disc["Exact AMM Discretizer\n(Curve D/get_y · UniV3 Ticks)"] --> Book
    Book --> Pricer["Avellaneda-Stoikov Pricer\n+ VPIN / Markout Defense"]
    Inv["Multi-Currency Inventory\n(USD · RLUSD · USDC · EURC · CAD)"] --> Pricer
    Pricer --> RFQ["Ed25519 Signed Firm Quote\n(Millisecond TTL · Replay Guard)"]
    RFQ --> SOR["Smart Order Router & Auto-Hedger\n(Internalization + Convex Split)"]
```

## Measured Performance (`v0.1.0`)

Measured on `Intel(R) Xeon(R) CPU @ 2.30GHz` (`GOMAXPROCS=4`, `go test -bench=. -benchmem ./internal/orderbook`):

- **Venue Snapshot Ingestion & Fee-Adjusted Normalization**: **`1.29 µs/op`** (`~778,000 updates/sec`, `848 B/op`, `8 allocs/op`)
- **Multi-Venue `$1,000,000` Consolidated Sweep (4 Venues, Gas-Aware Pruning)**: **`11.58 µs/op`** (`~86,000 sweeps/sec`, `6,448 B/op`, `27 allocs/op`)

## Phased Engineering Roadmap

- [x] **Phase 1 (`v0.1.0`) — Fixed-Point Core & Consolidated Multi-Venue L2 Book**: 128-bit overflow-safe `1e8` fixed-point arithmetic (`internal/fixed`), exact Curve StableSwap ($D$/`get_y`, including rate-scaled FX pools) and Uniswap v3 multi-tick AMM L2 discretizers (`internal/orderbook`), fee-adjusted venue merge, `MaxStalenessMs` circuit breaker, gas-aware VWAP sweeping, CLI demo (`cmd/demo-book`), and [`ADR-001`](docs/adr/001-consolidated-book-and-amm-discretization.md).
- [ ] **Phase 2 (`v0.2.0`) — Async WebSocket / RPC Venue Feeds & Deterministic Replay Harness**: Live Coinbase, Kraken, XRPL, and Ethereum RPC ingestion pipelines with coalescing queues, backoff reconnects, NDJSON market-data recorder/replay, and `ADR-002`.
- [ ] **Phase 3 (`v0.3.0`) — Avellaneda-Stoikov Inventory Skew Pricer & Ed25519 Signed Firm Quotes**: Multi-currency inventory ledger, reservation-price skew + optimal spread engine, triangular FX leg synthesis (`EURC/CAD`), Ed25519 tamper-proof RFQ signing with millisecond TTL & nonce replay protection, REST/WS RFQ API, and `ADR-003`.
- [ ] **Phase 4 (`v0.4.0`) — Toxic Flow Detection (VPIN + Multi-Horizon Markout) & Dynamic Guardrails**: Bulk-volume VPIN calculator, `+1s/+5s/+30s/+60s` client markout toxicity scoring, dynamic spread widening, clip throttling, depeg skew protection, Kill-Switch, and `ADR-004`.
- [ ] **Phase 5 (`v0.5.0`) — Smart Order Router (SOR) & Post-Trade Auto-Hedger**: Internalization netting window, convex marginal-cost water-filling splitter across CEX + XRPL + Curve/Uniswap v3 net of fees/gas/MEV, partial-fill waterfall fallback, hedge slippage PnL attribution, and `ADR-005`.
- [ ] **Phase 6 (`v1.0.0`) — Observability, Python Quantitative Backtest Report & Production Packaging**: Prometheus `/metrics`, 1,000-RFQ institutional trading-day & depeg/toxic-flow stress-test simulator in Python 3.12 with SVG charts (`RESEARCH_REPORT.md`), `BENCHMARKS.md`, `openapi.yaml`, and `Dockerfile`.

## Quickstart

```bash
make vet        # Static analysis
make test       # Unit tests + race detector + coverage
make bench      # Microsecond ingestion & consolidated sweep benchmarks
make demo-book  # Multi-venue RLUSD/USDC & EURC/USDC consolidated L2 + sweep demo
```

## License

MIT — © 2026 Shawn Wang
