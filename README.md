# stablecoin-rfq-pricing-and-hedger

[![CI](https://github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/actions/workflows/ci.yml/badge.svg)](https://github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/actions/workflows/ci.yml)
![Go 1.24](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)
![Python 3.12](https://img.shields.io/badge/Python-3.12-3776AB?logo=python&logoColor=white)
![Release](https://img.shields.io/badge/version-v1.0.0-brightgreen)

An **institutional stablecoin & multi-currency FX OTC RFQ auto-quoting, toxic-flow defense, and cross-venue inventory hedging engine** covering `USD / RLUSD / USDC / EURC / CAD` corridors—engineered with investment-bank OTC FX/Rates trading-desk architecture for stablecoin liquidity hubs (Circle Mint Partners, Ripple Liquidity Hub, Galaxy / FalconX institutional OTC desks).

Built with **Go 1.24 (zero external dependencies in core)** for deterministic microsecond-scale L2 aggregation, Ed25519 firm quoting, and convex hedging, paired with **Python 3.12 (zero external dependencies)** quantitative stress-test & SVG PnL attribution reporting across 6 versioned milestones (`v0.1.0` → `v1.0.0`).

---

## System Architecture

```mermaid
flowchart LR
    CEX["CEX CLOBs\n(Coinbase · Kraken WS v2)"] --> Pipe["Async Conflating Pipeline\n(RFC 6455 WS · Backoff · Replay)"]
    XRPL["XRPL Native CLOB\n(book_offers)"] --> Pipe
    AMM["Ethereum AMMs\n(Curve StableSwap · Uniswap v3)"] --> Disc["Exact AMM Discretizer\n(Curve D/get_y · UniV3 Ticks)"] --> Pipe
    Pipe --> Book["Consolidated L2 Book\n(Fee-Adjusted · Staleness Guard)"]
    Book --> Pricer["Avellaneda-Stoikov Pricer\n(Sweep Anchor · Triangular Cross)"]
    Inv["Multi-Currency Inventory\n(USD · RLUSD · USDC · EURC · CAD)"] --> Pricer
    Tox["Toxic Flow Defense\n(VPIN · +1s/+5s/+30s/+60s Markout · Depeg Guard)"] --> Pricer
    Pricer --> RFQ["Ed25519 Signed Firm Quote API\n(Millisecond TTL · Replay Protection)"]
    RFQ --> Hedge["Post-Trade Auto-Hedger\n(Internalization Buffer + Convex SOR + Waterfall)"]
    Hedge --> Inv
```

## Measured Performance (`v1.0.0`)

See full report in [`BENCHMARKS.md`](BENCHMARKS.md) (`Intel Xeon @ 2.30GHz`, `GOMAXPROCS=4`):

- **Venue L2 Snapshot Ingestion & Fee Normalization**: **`1.34 µs/op`** (`~749,000 updates/sec`, `848 B/op`)
- **4-Venue `$1,000,000` Consolidated Sweep (Gas-Aware Pruning)**: **`12.01 µs/op`** (`~83,200 sweeps/sec`, `6,448 B/op`)
- **Convex Multi-Venue SOR `$5,000,000` Split (`2^k` Gas Subset Opt)**: **`24.60 µs/op`** (`~40,600 routes/sec`, `7,664 B/op`)
- **End-to-End Avellaneda-Stoikov RFQ + Ed25519 Firm Quote Signing**: **`48.31 µs/op`** (`~20,700 quotes/sec`, `1,479 B/op`)

## Quantitative Stress-Test Highlights (`1,000`-RFQ Trading Day)

See full quantitative analysis and charts in [`RESEARCH_REPORT.md`](RESEARCH_REPORT.md):

- **Adverse Selection Defense (`RLUSD/USDC` `-24 bps` Depeg + Sniper Shock)**: Deflected **`206`** informed HFT snipes (`6.63 bps` auto-detected `+5s` markout), boosting cumulative desk PnL from **`$54,887.92`** (naive desk) to **`$164,515.51`** (**`+$109,627.59`** uplift).
- **Zero-Fee Internalization**: Offset **`$32,400,000`** of opposing client base flow internally within the `$500k` netting threshold while capping peak absolute inventory deviation at **`$0.45M`**.
- **Convex Multi-Venue SOR Savings (`$5M EURC/USDC`)**: Split execution across Curve StableSwap-NG, Coinbase, Kraken, and Uniswap v3, cutting all-in impact from **`7.06 bps`** (best single venue) to **`4.87 bps`**—saving **`2.19 bps` (`$1,187.65`)** per `$5M` block.

![Cumulative OTC Desk PnL](docs/charts/pnl_attribution.svg)

---

## Completed Engineering Roadmap (`v0.1.0` → `v1.0.0`)

- [x] **Phase 1 (`v0.1.0`) — Fixed-Point Core & Consolidated Multi-Venue L2 Book**: 128-bit overflow-safe `1e8` arithmetic (`internal/fixed`), exact Curve StableSwap ($D$/`get_y`, rate-scaled FX pools) and Uniswap v3 multi-tick AMM L2 discretizers (`internal/orderbook`), fee-adjusted venue merge, `MaxStalenessMs` circuit breaker, gas-aware VWAP sweeping, and [`ADR-001`](docs/adr/001-consolidated-book-and-amm-discretization.md).
- [x] **Phase 2 (`v0.2.0`) — Async WebSocket / RPC Venue Feeds & Deterministic Replay**: Zero-dependency RFC 6455 WebSocket transport (`internal/feeds`), Coinbase/Kraken v2/XRPL/Curve protocol adapters, latest-value conflation queues, exponential backoff reconnects, NDJSON recorder & 3-regime stress replay (`internal/replay`), and [`ADR-002`](docs/adr/002-async-feed-ingestion-and-staleness-circuit-breaker.md) (PR #1).
- [x] **Phase 3 (`v0.3.0`) — Avellaneda-Stoikov Pricer & Ed25519 Signed Firm Quotes**: Multi-currency inventory ledger (`internal/inventory`), sweep-anchored Avellaneda-Stoikov inventory skew + triangular `EURC/CAD` synthesis (`internal/pricer`), Ed25519 signed firm quote state machine with millisecond TTL & replay protection (`internal/rfq`), REST API (`internal/api`), and [`ADR-003`](docs/adr/003-avellaneda-stoikov-skew-and-ed25519-firm-quotes.md) (PR #2).
- [x] **Phase 4 (`v0.4.0`) — Toxic Flow Detection (VPIN + Markout) & Dynamic Guardrails**: Rolling VPIN calculator with 4-bucket warmup & BVC, `+1s/+5s/+30s/+60s` counterparty markout tracker, stablecoin depeg & kill-switch guardrails (`internal/toxicity`), adversarial simulation (`cmd/demo-toxic-sim`), and [`ADR-004`](docs/adr/004-vpin-markout-adverse-selection-controls.md) (PR #3).
- [x] **Phase 5 (`v0.5.0`) — Convex Smart Order Router & Post-Trade Auto-Hedger**: Exact fixed-gas subset marginal water-filling SOR with MEV buffer & single-venue savings attribution (`internal/sor`), internalization netting buffer, partial-fill waterfall re-routing & desk PnL attribution (`internal/hedger`), and [`ADR-005`](docs/adr/005-convex-sor-and-internalization-hedger.md) (PR #4).
- [x] **Phase 6 (`v1.0.0`) — Observability, Python Quant Backtest Report & Docker Packaging**: Full-stack `rfq-server` with Prometheus `/metrics`, 1,000-RFQ Go telemetry exporter (`cmd/sim-export`) + Python 3.12 SVG report generator (`analytics/generate_report.py`), [`RESEARCH_REPORT.md`](RESEARCH_REPORT.md), [`BENCHMARKS.md`](BENCHMARKS.md), [`openapi.yaml`](openapi.yaml), and [`Dockerfile`](Dockerfile) (PR #5).

---

## REST API (`v1.0.0` — [`openapi.yaml`](openapi.yaml))

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `GET` | `/healthz` | Service health & Ed25519 public verification key |
| `GET` | `/metrics` | Prometheus metrics (`rfq_vpin_score`, `rfq_hedger_sor_savings_quote`, `rfq_desk_net_realized_pnl_quote`, inventory skew) |
| `GET` | `/v1/inventory` | Live `USD / RLUSD / USDC / EURC / CAD` positions & hard-limit utilization |
| `GET` | `/v1/book/{base}/{quote}` | Consolidated fee-adjusted L2 depth, TOB spread & staleness health |
| `POST` | `/v1/rfq/quote` | Issue Ed25519 Signed Firm Quote with AS skew & spread attribution |
| `POST` | `/v1/rfq/execute` | Atomic signature/TTL/replay check, inventory booking & post-trade auto-hedge (`200`/`403`/`409`/`410`) |

## Quickstart

```bash
# Run full static analysis, -race tests, microsecond benchmarks, all 4 demos, and Python report
make verify-all

# Individual interactive demos
make demo-book       # Multi-venue RLUSD/USDC & EURC/USDC consolidated book + staleness eviction
make demo-feed       # 3-regime async conflating pipeline & Kraken outage replay
make demo-toxic-sim  # Adversarial sniper vs benign corporate flow PnL comparison
make demo-hedge      # Internalization netting + $2M/$5M Convex SOR split + waterfall recovery
make sim-report      # Re-run 1,000-RFQ Go simulation & regenerate SVG charts + RESEARCH_REPORT.md

# Launch institutional HTTP server (or containerized via docker compose up --build)
make run-server
```

## License

MIT — © 2026 Shawn Wang
