# ADR-001: Fixed-Point Pricing, AMM L2 Discretization & Staleness Circuit-Breaking

- **Status**: Accepted (`v0.1.0`)
- **Date**: 2026-12-27
- **Deciders**: Shawn Wang

## Context

An institutional stablecoin & multi-currency FX OTC RFQ desk (`USD / RLUSD / USDC / EURC / CAD`) must aggregate heterogeneous liquidity across traditional centralized order books (Coinbase, Kraken), on-chain order books (XRPL native CLOB), and continuous Automated Market Makers (Ethereum Curve StableSwap and Uniswap v3) in real time before pricing firm quotes or dispatching hedges. Three core microstructure hazards arise when unifying these venues:

1. **Floating-point rounding drift**: Computing fee-adjusted effective quotes, VWAPs, and multi-million-dollar hedge notionals in IEEE 754 `float64` creates sub-pip reconciliation discrepancies between quoted prices, audit logs, and ledger settlements.
2. **Apples-to-oranges venue comparison**: A CEX CLOB with a tight raw spread (`0.99996 / 1.00004`) and a `3.00 bps` taker fee can be strictly more expensive to sweep than an XRPL CLOB (`0.50 bps` fee) or a Curve StableSwap pool (`1.00 bps` fee + fixed Ethereum gas). Conversely, on small clips (`$1k–$5k`), amortizing `$2.50–$15.00` of Ethereum gas across a tiny AMM fill destroys execution quality.
3. **Stale-quote adverse selection ("picking off")**: If a single venue feed lags or stalls during a macro FX shock or stablecoin depeg, leaving its outdated top-of-book in the consolidated view causes the RFQ engine to stream mispriced firm quotes that toxic arbitrageurs immediately snipe.

## Decision

1. **128-Bit Overflow-Safe Fixed-Point Arithmetic (`internal/fixed`)**:
   - Represent all prices and base/quote quantities as signed `int64` scaled by `1e8` (8 decimal places; sub-pip FX resolution down to `0.0001 bps`, up to `~92B` units).
   - Represent proportional fees and spreads in parts-per-million (`1e6`, where `100 ppm == 1.00 bps`).
   - Route all `MulDiv`, `Mul`, `Div`, and fee adjustments through `math/bits.Mul64` / `bits.Div64` with conservative directional rounding (`ApplyAskFee` rounds up; `ApplyBidFee` truncates down).

2. **Exact Mathematical AMM-to-L2 Discretization (`internal/orderbook/amm.go`)**:
   - **Curve StableSwap (including rate-scaled FX pools)**: Solve the exact 2-coin invariant $4A(x+y)+D = 4AD + D^3/(4xy)$ via Newton-Raphson for $D$ and the numerically stable closed-form quadratic for $y'$, projecting consecutive institutional clip increments (`50k .. 3M` base units) into exact marginal L2 bid/ask slices.
   - **Uniswap v3 Concentrated Liquidity**: Traverse exact $\sqrt{P}$ tick boundaries across overlapping liquidity bands ($L = \sqrt{x_{\text{virt}} y_{\text{virt}}}$), accumulating exact $\Delta x$ and $\Delta y$ across tick crossings into synthetic L2 price levels.

3. **Fee-Adjusted Consolidated Book with Staleness Guard & Gas-Aware Sweeping (`internal/orderbook/book.go`)**:
   - Pre-compute fee-adjusted `NetPrice` at snapshot ingestion time (outside the write lock) and enforce monotonic per-venue sequence checks.
   - Apply a clock-injected `MaxStalenessMs` circuit breaker (default `1500ms`) that automatically evicts stale venues from Top-of-Book and VWAP Sweeps until fresh heartbeats resume.
   - Run a gas-aware pruning pass on `Sweep` so fixed on-chain gas costs never degrade `AllInVWAP` on small clips when zero-gas CLOB liquidity is strictly cheaper all-in.

## Consequences

- **Positive**: Unified sub-10µs consolidated sweep pricing across CEX CLOBs, XRPL CLOB, and Ethereum AMMs with deterministic, zero-external-dependency core logic ready for Day 2 async WebSocket/RPC feeds and Day 3 Avellaneda-Stoikov RFQ pricing.
- **Trade-off**: Discretizing continuous AMMs into fixed slice ladders introduces minor quantization error between slice boundaries; Day 5's Smart Order Router (`v0.5.0`) will refine marginal splits continuously when dispatching live post-trade hedges.
