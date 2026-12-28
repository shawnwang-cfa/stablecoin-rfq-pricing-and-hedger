# ADR-005: Convex Marginal-Cost Smart Order Router & Internalization Auto-Hedger

- **Status**: Accepted (`v0.5.0`)
- **Date**: 2026-12-27
- **Deciders**: Shawn Wang

## Context

Once a client lifts an Ed25519 Signed Firm Quote (`$1M–$5M`), the OTC desk inherits immediate directional inventory risk. Hedging naively on a single centralized exchange incurs steep L2 market impact, whereas blindly spraying small legs across Ethereum AMMs wastes fixed gas and leaks value to MEV sandwichers. Furthermore, hedging every `$100k` client ticket immediately pays unnecessary external taker fees when opposing client orders arrive seconds later.

## Decision

1. **Exact Gas-Subset Convex Marginal-Cost Water-Filling (`internal/sor`)**:
   - Adjust every level by proportional taker fee plus a configurable `AMMMEVBufferPpm` (default `15 ppm` on public Ethereum pools).
   - Because fixed on-chain gas introduces a non-convex step cost per touched AMM, evaluate all $2^k$ subsets of gas-bearing venues ($k \le 3$ per pair ⇒ $\le 8$ evaluations) using exact marginal-price water-filling, selecting the globally optimal all-in split.
   - Compute a `SingleVenueBaseline` on every route to quantify exact dollar and bps execution savings.
2. **Internalization Window & Partial-Fill Waterfall (`internal/hedger`)**:
   - Buffer signed net exposure per pair below `InternalizeThreshold` (e.g., `$250,000`) so opposing client buys and sells net internally at zero taker cost.
   - When net exposure crosses the threshold, dispatch IOC child orders via `VenueExecutor`; any partial fill or rejection excludes the depleted venue and triggers deterministic waterfall re-routing of the residual notional, booking all realized fills back into `inventory.Ledger` with full PnL attribution (`GrossSpreadCapture - HedgeSlippage`).

## Consequences

- **Positive**: Measurable multi-bps savings on `$2M–$5M` institutional blocks compared to single-venue CEX execution, resilient partial-fill recovery, and zero-fee internalization of opposing retail/corporate flow.
- **Trade-off**: Exact subset search assumes a bounded number of gas-bearing on-chain venues ($k \le 6$) per currency pair; larger venue universes fall back to greedy marginal water-filling.
