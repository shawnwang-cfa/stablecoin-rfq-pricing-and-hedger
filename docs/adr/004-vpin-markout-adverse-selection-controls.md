# ADR-004: VPIN Order-Flow Toxicity, Multi-Horizon Markout & Dynamic Risk Guardrails

- **Status**: Accepted (`v0.4.0`)
- **Date**: 2026-12-27
- **Deciders**: Shawn Wang

## Context

Issuing zero-last-look Ed25519 Signed Firm Quotes exposes an OTC stablecoin & FX desk to severe **adverse selection** from latency arbitrageurs and informed cross-venue snipers who lift firm quotes right before price jumps or stablecoin depegs. Widening spreads uniformly across all clients solves toxicity at the expense of losing competitive hit-ratio on benign corporate treasury flow.

## Decision

1. **Rolling VPIN Order-Flow Monitor (`internal/toxicity/vpin.go`)**:
   - Aggregate order flow into equal-volume buckets ($V$) supporting both explicit RFQ aggressor sides and Bulk Volume Classification ($\Phi(\Delta P / \sigma)$), computing $\text{VPIN} = \frac{1}{NV}\sum |V_\tau^B - V_\tau^S| \in [0, 1]$.
   - Scale half-spreads smoothly (`1.0x` → `3.5x`) and throttle max clip size (`100%` → `25%`) when VPIN crosses `0.50`, halting automated firm quoting above `0.90`.
2. **Multi-Horizon Counterparty Markout Scoring (`internal/toxicity/markout.go`)**:
   - Measure post-fill mid-price drift at `+1s`, `+5s`, `+30s`, and `+60s` per `client_id` from the desk's PnL perspective.
   - Apply targeted adverse-selection surcharges (`1.25x` observed negative markout, capped at `25 bps`) **only** to counterparties exhibiting persistent informed alpha, preserving tight Tier-1 spreads for benign clients.
3. **Stablecoin Depeg & Kill-Switch Breakers (`internal/toxicity/guard.go`)**:
   - Monitor $|M - 1.00|$ on USD-pegged pairs (`RLUSD/USDC`, `USDC/USD`, `RLUSD/USD`), adding asymmetric protection above `15 bps` deviation and halting automated firm quotes above `100 bps` or on manual kill-switch engagement.

## Consequences

- **Positive**: Surgical protection against informed snipers (turning negative desk PnL positive in adversarial simulations via `make demo-toxic-sim`) without penalizing benign corporate treasury clients.
- **Trade-off**: Markout tracking requires at least one post-fill observation window (`+1s/+5s`) to identify a brand-new toxic counterparty; VPIN acts as the market-wide first line of defense before client-level history accumulates.
