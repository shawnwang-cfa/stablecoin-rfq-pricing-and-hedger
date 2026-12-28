#!/usr/bin/env python3
"""
Quantitative Backtest Report & Publication SVG Chart Generator (Python 3.12 stdlib).

Consumes telemetry exported by the live Go engine (`cmd/sim-export`) and produces:
  1. docs/charts/pnl_attribution.svg       — Cumulative Desk PnL (Full Engine vs Naive Desk)
  2. docs/charts/inventory_and_skew.svg    — RLUSD Inventory Mean-Reversion, AS Skew & VPIN
  3. docs/charts/sor_savings_by_clip.svg   — Multi-Venue Convex SOR vs Single-Venue Execution
  4. RESEARCH_REPORT.md                    — Quantitative OTC Desk Stress-Test Memo
"""

from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Any


ROOT = Path(__file__).resolve().parent.parent
INPUT_JSON = ROOT / "analytics" / "sim_results.json"
CHART_DIR = ROOT / "docs" / "charts"
REPORT_MD = ROOT / "RESEARCH_REPORT.md"


def svg_line_path(xs: list[float], ys: list[float]) -> str:
    return " ".join(f"{'M' if i == 0 else 'L'}{x:.1f},{y:.1f}" for i, (x, y) in enumerate(zip(xs, ys)))


def scale_x(val: float, vmin: float, vmax: float, left: float, width: float) -> float:
    if vmax <= vmin:
        return left
    return left + ((val - vmin) / (vmax - vmin)) * width


def scale_y(val: float, vmin: float, vmax: float, top: float, height: float) -> float:
    if vmax <= vmin:
        return top + height / 2.0
    return top + height - ((val - vmin) / (vmax - vmin)) * height


def render_pnl_svg(data: dict[str, Any]) -> str:
    series = data["series"]
    w, h = 880, 400
    pad_l, pad_r, pad_t, pad_b = 76, 36, 56, 52
    pw, ph = w - pad_l - pad_r, h - pad_t - pad_b

    steps = [p["step"] for p in series]
    full_pnl = [p["full_cum_pnl_usd"] for p in series]
    naive_pnl = [p["naive_cum_pnl_usd"] for p in series]

    ymin = min(min(full_pnl), min(naive_pnl), 0.0)
    ymax = max(max(full_pnl), max(naive_pnl), 1.0)
    margin = (ymax - ymin) * 0.12
    ymin -= margin
    ymax += margin

    xs = [scale_x(s, 0, data["total_rfqs"], pad_l, pw) for s in steps]
    y_full = [scale_y(v, ymin, ymax, pad_t, ph) for v in full_pnl]
    y_naive = [scale_y(v, ymin, ymax, pad_t, ph) for v in naive_pnl]

    shock_x1 = scale_x(350, 0, data["total_rfqs"], pad_l, pw)
    shock_x2 = scale_x(650, 0, data["total_rfqs"], pad_l, pw)

    grid_lines = []
    for k in range(5):
        val = ymin + (ymax - ymin) * k / 4.0
        gy = scale_y(val, ymin, ymax, pad_t, ph)
        grid_lines.append(
            f'<line x1="{pad_l}" y1="{gy:.1f}" x2="{w-pad_r}" y2="{gy:.1f}" stroke="#e5e7eb" stroke-dasharray="3,3"/>'
            f'<text x="{pad_l-10}" y="{gy+4:.1f}" text-anchor="end" font-size="11" fill="#4b5563">${val:,.0f}</text>'
        )

    x_ticks = []
    for tick in (0, 200, 350, 500, 650, 800, 1000):
        tx = scale_x(tick, 0, data["total_rfqs"], pad_l, pw)
        x_ticks.append(
            f'<line x1="{tx:.1f}" y1="{pad_t+ph}" x2="{tx:.1f}" y2="{pad_t+ph+5}" stroke="#6b7280"/>'
            f'<text x="{tx:.1f}" y="{pad_t+ph+20}" text-anchor="middle" font-size="11" fill="#4b5563">{tick}</text>'
        )

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" font-family="ui-sans-serif, system-ui, -apple-system, sans-serif">
  <rect width="{w}" height="{h}" fill="#ffffff" rx="8"/>
  <text x="{pad_l}" y="26" font-size="16" font-weight="700" fill="#111827">Cumulative OTC Desk PnL: Full Defended Engine vs. Naive Desk (1,000 RFQs)</text>
  <text x="{pad_l}" y="44" font-size="12" fill="#6b7280">RLUSD/USDC Corridor · Avellaneda-Stoikov Skew + VPIN/Markout Defense + Convex SOR</text>

  <rect x="{shock_x1:.1f}" y="{pad_t}" width="{shock_x2-shock_x1:.1f}" height="{ph}" fill="#fee2e2" opacity="0.55"/>
  <text x="{(shock_x1+shock_x2)/2:.1f}" y="{pad_t+16}" text-anchor="middle" font-size="11" font-weight="600" fill="#991b1b">Regime 2: -24 bps Depeg + Toxic Sniper Wave</text>

  {''.join(grid_lines)}
  {''.join(x_ticks)}
  <line x1="{pad_l}" y1="{pad_t}" x2="{pad_l}" y2="{pad_t+ph}" stroke="#374151" stroke-width="1.2"/>
  <line x1="{pad_l}" y1="{pad_t+ph}" x2="{w-pad_r}" y2="{pad_t+ph}" stroke="#374151" stroke-width="1.2"/>

  <path d="{svg_line_path(xs, y_naive)}" fill="none" stroke="#9ca3af" stroke-width="2.2" stroke-dasharray="6,4"/>
  <path d="{svg_line_path(xs, y_full)}" fill="none" stroke="#0f766e" stroke-width="2.8"/>

  <rect x="{pad_l+12}" y="{pad_t+28}" width="320" height="50" fill="#ffffff" fill-opacity="0.92" stroke="#d1d5db" rx="5"/>
  <line x1="{pad_l+24}" y1="{pad_t+45}" x2="{pad_l+50}" y2="{pad_t+45}" stroke="#0f766e" stroke-width="3"/>
  <text x="{pad_l+58}" y="{pad_t+49}" font-size="12" font-weight="600" fill="#111827">Full Defended Engine: ${data['full_total_pnl_usd']:,.2f}</text>
  <line x1="{pad_l+24}" y1="{pad_t+65}" x2="{pad_l+50}" y2="{pad_t+65}" stroke="#9ca3af" stroke-width="2.2" stroke-dasharray="6,4"/>
  <text x="{pad_l+58}" y="{pad_t+69}" font-size="12" fill="#4b5563">Naive Desk (No Defense): ${data['naive_total_pnl_usd']:,.2f}</text>

  <text x="{pad_l + pw/2:.1f}" y="{h-10}" text-anchor="middle" font-size="12" fill="#374151">RFQ Sequence Number</text>
</svg>
"""


def render_inventory_vpin_svg(data: dict[str, Any]) -> str:
    series = data["series"]
    w, h = 880, 440
    pad_l, pad_r = 72, 36
    pw = w - pad_l - pad_r

    steps = [p["step"] for p in series]
    inv_dev = [p["inventory_dev_m"] for p in series]
    vpins = [p["vpin"] for p in series]

    xs = [scale_x(s, 0, data["total_rfqs"], pad_l, pw) for s in steps]
    shock_x1 = scale_x(350, 0, data["total_rfqs"], pad_l, pw)
    shock_x2 = scale_x(650, 0, data["total_rfqs"], pad_l, pw)

    # Top panel: Inventory Deviation ($M)
    t1, h1 = 54, 145
    inv_max = max(max(abs(v) for v in inv_dev), 0.6) * 1.15
    y_inv = [scale_y(v, -inv_max, inv_max, t1, h1) for v in inv_dev]
    y_zero = scale_y(0.0, -inv_max, inv_max, t1, h1)

    # Bottom panel: VPIN [0, 1]
    t2, h2 = 242, 145
    y_vpin = [scale_y(v, 0.0, 1.0, t2, h2) for v in vpins]
    y_warn = scale_y(0.50, 0.0, 1.0, t2, h2)

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" font-family="ui-sans-serif, system-ui, -apple-system, sans-serif">
  <rect width="{w}" height="{h}" fill="#ffffff" rx="8"/>
  <text x="{pad_l}" y="26" font-size="16" font-weight="700" fill="#111827">Inventory Mean-Reversion (Auto-Hedger) &amp; Real-Time VPIN Toxicity</text>
  <text x="{pad_l}" y="43" font-size="12" fill="#6b7280">Top: RLUSD Net Inventory Deviation ($M, bounded via $500k internalization window) · Bottom: Rolling VPIN Score</text>

  <rect x="{shock_x1:.1f}" y="{t1}" width="{shock_x2-shock_x1:.1f}" height="{h1}" fill="#fef3c7" opacity="0.55"/>
  <rect x="{shock_x1:.1f}" y="{t2}" width="{shock_x2-shock_x1:.1f}" height="{h2}" fill="#fee2e2" opacity="0.50"/>

  <line x1="{pad_l}" y1="{y_zero:.1f}" x2="{w-pad_r}" y2="{y_zero:.1f}" stroke="#9ca3af" stroke-dasharray="4,3"/>
  <line x1="{pad_l}" y1="{t1}" x2="{pad_l}" y2="{t1+h1}" stroke="#374151"/>
  <line x1="{pad_l}" y1="{t1+h1}" x2="{w-pad_r}" y2="{t1+h1}" stroke="#374151"/>
  <text x="{pad_l-8}" y="{t1+10}" text-anchor="end" font-size="11" fill="#4b5563">+{inv_max:.2f}M</text>
  <text x="{pad_l-8}" y="{y_zero+4:.1f}" text-anchor="end" font-size="11" fill="#4b5563">0.00M</text>
  <text x="{pad_l-8}" y="{t1+h1}" text-anchor="end" font-size="11" fill="#4b5563">-{inv_max:.2f}M</text>
  <path d="{svg_line_path(xs, y_inv)}" fill="none" stroke="#1d4ed8" stroke-width="2.2"/>
  <text x="{pad_l+10}" y="{t1+16}" font-size="11" font-weight="600" fill="#1e3a8a">RLUSD Net Deviation (Peak Abs: ${data['max_abs_inv_dev_m']:.2f}M)</text>

  <line x1="{pad_l}" y1="{y_warn:.1f}" x2="{w-pad_r}" y2="{y_warn:.1f}" stroke="#dc2626" stroke-dasharray="5,4"/>
  <text x="{w-pad_r-6}" y="{y_warn-5:.1f}" text-anchor="end" font-size="10" font-weight="600" fill="#dc2626">VPIN Spread-Widening Threshold (0.50)</text>
  <line x1="{pad_l}" y1="{t2}" x2="{pad_l}" y2="{t2+h2}" stroke="#374151"/>
  <line x1="{pad_l}" y1="{t2+h2}" x2="{w-pad_r}" y2="{t2+h2}" stroke="#374151"/>
  <text x="{pad_l-8}" y="{t2+10}" text-anchor="end" font-size="11" fill="#4b5563">1.00</text>
  <text x="{pad_l-8}" y="{y_warn+4:.1f}" text-anchor="end" font-size="11" fill="#4b5563">0.50</text>
  <text x="{pad_l-8}" y="{t2+h2}" text-anchor="end" font-size="11" fill="#4b5563">0.00</text>
  <path d="{svg_line_path(xs, y_vpin)}" fill="none" stroke="#b91c1c" stroke-width="2.4"/>
  <text x="{pad_l+10}" y="{t2+16}" font-size="11" font-weight="600" fill="#991b1b">Rolling VPIN Toxicity (Peak: {data['peak_vpin']:.3f})</text>

  <text x="{pad_l + pw/2:.1f}" y="{h-12}" text-anchor="middle" font-size="12" fill="#374151">RFQ Sequence Number (1 → {data['total_rfqs']})</text>
</svg>
"""


def render_sor_clips_svg(data: dict[str, Any]) -> str:
    clips = data["sor_clips"]
    w, h = 880, 380
    pad_l, pad_r, pad_t, pad_b = 72, 36, 58, 60
    pw, ph = w - pad_l - pad_r, h - pad_t - pad_b

    ymax = max(max(c["single_cex_impact_bps"], c["sor_impact_bps"]) for c in clips) * 1.22
    group_w = pw / len(clips)
    bar_w = min(46.0, group_w * 0.30)

    bars = []
    for idx, c in enumerate(clips):
        cx = pad_l + group_w * (idx + 0.5)
        h_single = (c["single_cex_impact_bps"] / ymax) * ph
        h_sor = (c["sor_impact_bps"] / ymax) * ph
        y_single = pad_t + ph - h_single
        y_sor = pad_t + ph - h_sor

        label = f"${c['clip_usd']/1_000_000:.1f}M" if c["clip_usd"] >= 1_000_000 else f"${c['clip_usd']/1_000:.0f}k"
        bars.append(
            f'<rect x="{cx-bar_w-4:.1f}" y="{y_single:.1f}" width="{bar_w:.1f}" height="{h_single:.1f}" fill="#94a3b8" rx="3"/>'
            f'<text x="{cx-bar_w/2-4:.1f}" y="{y_single-5:.1f}" text-anchor="middle" font-size="10" fill="#475569">{c["single_cex_impact_bps"]:.2f}</text>'
            f'<rect x="{cx+4:.1f}" y="{y_sor:.1f}" width="{bar_w:.1f}" height="{h_sor:.1f}" fill="#0f766e" rx="3"/>'
            f'<text x="{cx+bar_w/2+4:.1f}" y="{y_sor-5:.1f}" text-anchor="middle" font-size="10" font-weight="700" fill="#0f766e">{c["sor_impact_bps"]:.2f}</text>'
            f'<text x="{cx:.1f}" y="{pad_t+ph+20}" text-anchor="middle" font-size="12" font-weight="600" fill="#111827">{label}</text>'
            f'<text x="{cx:.1f}" y="{pad_t+ph+36}" text-anchor="middle" font-size="10" fill="#047857">Save ${c["savings_usd"]:,.0f}</text>'
        )

    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" font-family="ui-sans-serif, system-ui, -apple-system, sans-serif">
  <rect width="{w}" height="{h}" fill="#ffffff" rx="8"/>
  <text x="{pad_l}" y="26" font-size="16" font-weight="700" fill="#111827">EURC/USDC Hedge All-In Execution Impact (bps): Single Venue vs. Convex SOR</text>
  <text x="{pad_l}" y="44" font-size="12" fill="#6b7280">Lower is better · Net of taker fees, Curve/Uniswap v3 bonding-curve slippage, MEV buffer, and amortized Ethereum gas</text>

  <line x1="{pad_l}" y1="{pad_t}" x2="{pad_l}" y2="{pad_t+ph}" stroke="#374151"/>
  <line x1="{pad_l}" y1="{pad_t+ph}" x2="{w-pad_r}" y2="{pad_t+ph}" stroke="#374151"/>
  {''.join(bars)}

  <rect x="{pad_l+12}" y="{pad_t+10}" width="260" height="44" fill="#ffffff" fill-opacity="0.92" stroke="#d1d5db" rx="5"/>
  <rect x="{pad_l+22}" y="{pad_t+20}" width="12" height="10" fill="#94a3b8" rx="2"/>
  <text x="{pad_l+40}" y="{pad_t+29}" font-size="11" fill="#475569">Best Single Venue All-In Impact (bps)</text>
  <rect x="{pad_l+22}" y="{pad_t+36}" width="12" height="10" fill="#0f766e" rx="2"/>
  <text x="{pad_l+40}" y="{pad_t+45}" font-size="11" font-weight="600" fill="#0f766e">Convex Multi-Venue SOR Impact (bps)</text>
</svg>
"""


def render_report_md(data: dict[str, Any]) -> str:
    clip_rows = "\n".join(
        f"| `${c['clip_usd']:,.0f}` | `{c['single_cex_impact_bps']:.2f} bps` | `{c['sor_impact_bps']:.2f} bps` | **`{c['savings_bps']:.2f} bps`** | **`${c['savings_usd']:,.2f}`** |"
        for c in data["sor_clips"]
    )
    return f"""# Institutional OTC RFQ & Auto-Hedger Quantitative Stress-Test Report

Generated directly from a deterministic **1,000-RFQ institutional trading-day simulation** executed through the production Go engine (`cmd/sim-export` → `analytics/generate_report.py`).

## 1. Executive Summary (`RLUSD/USDC` 3-Regime Trading Day)

The simulation stresses the desk across three sequential market regimes:
1. **RFQs 1–350 (Normal Regime)**: Tight peg around `1.0000`, predominantly benign corporate treasury order flow (`12%` informed flow).
2. **RFQs 351–650 (Depeg & Toxic Sniper Shock)**: `-24 bps` stablecoin micro-depeg accompanied by a `42%` informed HFT sniper wave front-running `+6.5 bps` short-horizon jumps.
3. **RFQs 651–1,000 (Recovery)**: Peg mean-reversion and orderly inventory normalization.

| Performance Metric | Naive OTC Desk (Baseline) | Full Defended Engine (`v1.0.0`) | Delta / Impact |
| :--- | ---: | ---: | ---: |
| **Executed RFQs (out of 1,000)** | `{data['naive_fills']}` | `{data['full_fills']}` | Selective toxicity filtering |
| **Toxic Sniper Trades Deflected** | `0` | **`{data['snipes_deflected']}`** | VPIN + Markout spread shield |
| **Observed Sniper Markout (`+5s`)** | — | **`{data['sniper_markout_bps']:.2f} bps`** | Auto-detected adverse selection |
| **Cumulative Desk PnL (`t+5s` MTM)** | `${data['naive_total_pnl_usd']:,.2f}` | **`${data['full_total_pnl_usd']:,.2f}`** | **`+${data['defense_gain_usd']:,.2f}`** |
| **Internalized Base Volume (Zero Taker Fee)** | `$0` | **`${data['internalized_vol_usd']:,.0f}`** | Offset inside `$500k` buffer |
| **External SOR Hedge Waves Dispatched** | — | `{data['external_hedges']}` | Peak abs inv `${data['max_abs_inv_dev_m']:.2f}M` |
| **Peak Rolling VPIN Score** | — | `{data['peak_vpin']:.3f}` | Smooth spread scaling & clip throttle |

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
{clip_rows}

![SOR Savings by Clip Size](docs/charts/sor_savings_by_clip.svg)

---

## Reproducing This Report

```bash
make sim-report
```
"""


def main() -> None:
    if not INPUT_JSON.exists():
        raise SystemExit(f"Missing simulation telemetry: {INPUT_JSON}. Run `go run ./cmd/sim-export` first.")
    data = json.loads(INPUT_JSON.read_text(encoding="utf-8"))
    os.makedirs(CHART_DIR, exist_ok=True)

    (CHART_DIR / "pnl_attribution.svg").write_text(render_pnl_svg(data), encoding="utf-8")
    (CHART_DIR / "inventory_and_skew.svg").write_text(render_inventory_vpin_svg(data), encoding="utf-8")
    (CHART_DIR / "sor_savings_by_clip.svg").write_text(render_sor_clips_svg(data), encoding="utf-8")
    REPORT_MD.write_text(render_report_md(data), encoding="utf-8")
    print(f"Generated 3 SVG charts in {CHART_DIR} and updated {REPORT_MD}")


if __name__ == "__main__":
    main()
