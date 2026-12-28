# ADR-002: Async Multi-Venue Ingestion, Conflating Queues & Deterministic Replay

- **Status**: Accepted (`v0.2.0`)
- **Date**: 2026-12-27
- **Deciders**: Shawn Wang

## Context

Subscribing concurrently to Coinbase, Kraken WebSocket v2, XRPL CLOB, and Ethereum AMM feeds introduces classic e-trading market-data failure modes:

1. **Head-of-line queue buildup during volatility spikes**: A standard FIFO channel buffers stale L2 snapshots when quote bursts arrive faster than downstream book updates, forcing the RFQ pricer to quote against lagging prices.
2. **Transient WebSocket disconnects**: Exchange gateways drop idle or load-balanced sockets unpredictably; naive reconnect loops either hammer endpoints or leave books silent.
3. **CI / backtest non-determinism**: Relying on live third-party WebSocket servers inside unit tests or employer evaluations causes flaky runs and makes depeg stress testing impossible to reproduce.

## Decision

1. **Zero-Dependency RFC 6455 WebSocket Transport & Protocol Parsers (`internal/feeds`)**:
   - Implement a minimal stdlib WebSocket client (`DialWS`, masked client frames, automatic Ping/Pong heartbeats) alongside stateless JSON protocol parsers (`ParseCoinbaseL2`, `ParseKrakenV2Book`, `ParseXRPLBookOffers`) tested directly against wire payloads.
2. **Per-`(Venue, Pair)` Latest-Value Conflation Queue (`IngestPipeline`)**:
   - Replace FIFO buffering with a coalescing map keyed by `(Venue, Pair)`: if a fresher snapshot arrives before the consumer drains the previous one, the stale intermediate frame is overwritten and counted in `CoalescedDrops`, bounding memory to $O(\text{Venues} \times \text{Pairs})$ and guaranteeing zero stale backlog.
   - Wrap every `Feed` in exponential backoff reconnection (`InitialBackoff` → `MaxBackoff`).
3. **NDJSON Recorder & Deterministic 3-Regime Stress Replay (`internal/replay`)**:
   - Record/load canonical NDJSON tapes and ship a reproducible 3-regime institutional tape (Normal Peg → `-28 bps` Micro-Depeg + Kraken Feed Outage → Mean-Reversion Recovery) runnable offline via `make demo-feed`.

## Consequences

- **Positive**: Bounded memory under quote storms, clean separation between transport and book normalization, and 100% deterministic CI verification of staleness circuit breaking.
- **Trade-off**: Conflating intermediate L2 ticks is ideal for RFQ quoting and top-of-book sweeps, though tick-by-tick trade-flow analysis (Phase 4 VPIN) must ingest trade prints separately rather than conflating them.
