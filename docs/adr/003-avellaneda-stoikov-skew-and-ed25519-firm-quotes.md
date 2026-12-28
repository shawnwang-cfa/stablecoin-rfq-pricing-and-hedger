# ADR-003: Avellaneda-Stoikov Inventory Skew Pricing & Ed25519 Signed Firm Quotes

- **Status**: Accepted (`v0.3.0`)
- **Date**: 2026-12-27
- **Deciders**: Shawn Wang

## Context

Institutional stablecoin and OTC FX desks (Circle Mint Partners, Ripple Liquidity Hub, FalconX, bank e-FX desks) earn spread by providing instant, size-guaranteed firm quotes (`$100k–$10M`) while managing multi-currency inventory risk across `USD`, `RLUSD`, `USDC`, `EURC`, and `CAD`. Two operational failures erode desk profitability:

1. **Uncompensated inventory drift**: Quoting symmetric spreads around top-of-book mid allows directional client flow to load the desk with one-sided inventory until hard limits force distressed crossing of external spreads.
2. **Last-look disputes & quote tampering**: Unsigned JSON quotes with loose expiration checks invite replay attacks, clock-skew abuse, and counterparty execution disputes.

## Decision

1. **Sweep-Anchored Avellaneda-Stoikov Skew (`internal/pricer`)**:
   - Anchor each clip's base hedge cost directly to `ConsolidatedBook.Sweep(side, baseQty)` (including multi-venue market impact and amortized gas) rather than top-of-book mid, preventing underpricing on large institutional clips.
   - Shift reservation mid via $r(s,q,\tau) = s(1 - q\gamma\sigma^2\tau)$ using normalized multi-currency inventory deviation $q = (\text{Balance} - \text{Target})/\text{SoftLimit}$ from `internal/inventory`, paired with optimal half-spread $\delta^* = \frac{1}{2}\big(\gamma\sigma^2\tau + \frac{2}{\gamma}\ln(1 + \gamma/\kappa)\big)$ and client-tier commercial markups.
   - Support automatic **triangular FX synthesis** (e.g. `EURC/CAD` via `EURC/USDC` × `USDC/CAD`) whenever a direct book is absent.
2. **Ed25519 Signed Firm Quotes (`internal/rfq`)**:
   - Sign a canonical pipe-delimited quote payload (`RFQ-V1|quote_id|client_id|pair|side|qty|price|issued|expires|nonce`) using Go stdlib `crypto/ed25519`.
   - Enforce atomic verification on `POST /v1/rfq/execute`: cryptographic integrity (`403`), millisecond TTL (`410`), single-use idempotency (`409`), and hard inventory cap enforcement (`422`) before firing post-trade markout/hedging hooks.

## Consequences

- **Positive**: Self-balancing inventory skew, mathematically transparent spread attribution, and cryptographically verifiable firm quotes with zero external cryptographic dependencies.
- **Trade-off**: Strict firm quotes without last-look expose the desk to informed toxic flow during microsecond jumps—directly motivating Phase 4's VPIN + Markout adverse-selection defenses (`v0.4.0`).
