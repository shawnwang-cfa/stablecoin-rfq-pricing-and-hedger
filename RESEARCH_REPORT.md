# Institutional OTC RFQ & Auto-Hedger Quantitative Stress-Test Report

Generated directly from a deterministic **1,000-RFQ institutional trading-day simulation** executed through the production Go engine (`cmd/sim-export` → `analytics/generate_report.py`).

## 1. Executive Summary (`RLUSD/USDC` 3-Regime Trading Day)

The simulation stresses the desk across three sequential market regimes:
1. **RFQs 1–350 (Normal Regime)**: Tight peg around `1.0000`, predominantly benign corporate treasury order flow (`12%` informed flow).
2. **RFQs 351–650 (Depeg & Toxic Sniper Shock)**: `-24 bps` stablecoin micro-depeg accompanied by a `42%` informed HFT sniper wave front-running `+6.5 bps` short-horizon jumps.
3. **RFQs 651–1,000 (Recovery)**: Peg mean-reversion and orderly inventory normalization.

| Performance Metric | Naive OTC Desk (Baseline) | Full Defended Engine (`v1.0.0`) | Delta / Impact |
| :--- | ---: | ---: | ---: |
| **Executed RFQs (out of 1,000)** | `963` | `444` | Selective toxicity filtering |
| **Toxic Sniper Trades Deflected** | `0` | **`206`** | VPIN + Markout spread shield |
| **Observed Sniper Markout (`+5s`)** | — | **`6.63 bps`** | Auto-detected adverse selection |
| **Cumulative Desk PnL (`t+5s` MTM)** | `$54,887.92` | **`$164,515.51`** | **`+$109,627.59`** |
| **Internalized Base Volume (Zero Taker Fee)** | `$0` | **`$32,400,000`** | Offset inside `$500k` buffer |
| **External SOR Hedge Waves Dispatched** | — | `111` | Peak abs inv `$0.45M` |
| **Peak Rolling VPIN Score** | — | `0.921` | Smooth spread scaling & clip throttle |

---

## 2. Cumulative Desk PnL Attribution

![Cumulative OTC Desk PnL](docs/charts/pnl_attribution.svg)

---

## 3. Inventory Control & Real-Time VPIN Toxicity Dynamics

![Inventory Mean-Reversion and VPIN](docs/charts/inventory_and_skew.svg)

---

## 4. Multi-Venue Convex SOR vs. Single-Venue Hedging (`EURC/USDC`)

Evaluating simultaneous routing across **Coinbase CLOB**, **Kraken CLOB**, **Ethereum Curve StableSwap-NG**, and **Ethereum Uniswap v3** net of proportional taker fees, `15 ppm` public-AMM MEV buffer, and fixed Ethereum gas:

| Hedge Clip Size (EURC) | Best Single Venue Impact | Convex SOR All-In Impact | Slippage Saved (bps) | Dollar Savings (USDC) |
| ---: | ---: | ---: | ---: | ---: |
| `$100,000` | `1.98 bps` | `1.98 bps` | **`0.00 bps`** | **`$0.00`** |
| `$500,000` | `2.18 bps` | `2.18 bps` | **`0.00 bps`** | **`$0.00`** |
| `$1,000,000` | `2.59 bps` | `2.59 bps` | **`0.00 bps`** | **`$0.00`** |
| `$2,000,000` | `3.45 bps` | `3.35 bps` | **`0.10 bps`** | **`$22.42`** |
| `$5,000,000` | `7.06 bps` | `4.87 bps` | **`2.19 bps`** | **`$1,187.65`** |

![SOR Savings by Clip Size](docs/charts/sor_savings_by_clip.svg)

---

## Reproducing This Report

```bash
make sim-report
```
