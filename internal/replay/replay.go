// Package replay provides deterministic NDJSON market-data recording, replay
// playback, and synthetic institutional stress-scenario tape generation for
// offline backtesting, CI verification, and reproducible demos.
package replay

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

// RecordNDJSON appends a single VenueBookSnapshot as one JSON line to w.
func RecordNDJSON(w io.Writer, snap domain.VenueBookSnapshot) error {
	b, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("replay: marshal snapshot: %w", err)
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

// LoadNDJSON parses a newline-delimited JSON stream of VenueBookSnapshots.
func LoadNDJSON(r io.Reader) ([]domain.VenueBookSnapshot, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var out []domain.VenueBookSnapshot
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var snap domain.VenueBookSnapshot
		if err := json.Unmarshal(line, &snap); err != nil {
			return nil, fmt.Errorf("replay: line %d: %w", lineNum, err)
		}
		if err := snap.Validate(); err != nil {
			return nil, fmt.Errorf("replay: line %d invalid: %w", lineNum, err)
		}
		out = append(out, snap)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Feed replays a pre-recorded slice of VenueBookSnapshots at configurable speed.
// Set Speed <= 0 for max-speed deterministic replay (zero sleep).
type Feed struct {
	VenueName domain.VenueID
	Snapshots []domain.VenueBookSnapshot
	Speed     float64 // 0 = max speed; 1.0 = real-time; 10.0 = 10x faster
}

// Venue implements feeds.Feed.
func (f *Feed) Venue() domain.VenueID {
	if f.VenueName != "" {
		return f.VenueName
	}
	return "REPLAY"
}

// Run emits all snapshots in sequence and returns nil upon clean completion.
func (f *Feed) Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error {
	var prevTs int64
	for i, snap := range f.Snapshots {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if i > 0 && f.Speed > 0 && snap.TimestampMs > prevTs {
			deltaMs := float64(snap.TimestampMs-prevTs) / f.Speed
			if deltaMs > 0 {
				t := time.NewTimer(time.Duration(deltaMs * float64(time.Millisecond)))
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-t.C:
				}
			}
		}
		prevTs = snap.TimestampMs
		emit(snap)
	}
	return nil
}

// GenerateInstitutionalTape produces a deterministic 3-regime multi-venue tape
// for RLUSD/USDC covering:
//   - Ticks 0..9:  Normal tight peg (~1.0000) across Coinbase, Kraken, XRPL, Curve, UniV3
//   - Ticks 10..19: Micro-depeg shock (-28 bps to 0.9972) + Kraken feed stall (stale eviction!)
//   - Ticks 20..29: Mean-reversion recovery + Kraken reconnect
func GenerateInstitutionalTape(baseTimeMs int64, stepMs int64) []domain.VenueBookSnapshot {
	if stepMs <= 0 {
		stepMs = 250
	}
	out := make([]domain.VenueBookSnapshot, 0, 150)

	for tick := 0; tick < 30; tick++ {
		ts := baseTimeMs + int64(tick)*stepMs
		seq := uint64(tick + 1)

		// Regime mid-price trajectory.
		mid := 1.00000
		curveImbalance := 0.0
		switch {
		case tick >= 10 && tick < 20:
			// Depeg shock down to 0.9972 at tick 15, then partial bounce.
			dist := float64(tick - 10)
			if dist > 5 {
				dist = 10 - dist
			}
			mid = 1.00000 - 0.00056*dist
			curveImbalance = 3_500_000 * (dist / 5.0)
		case tick >= 20:
			// Recovery back to 1.00000.
			rem := float64(29-tick) / 10.0
			mid = 1.00000 - 0.0003*rem
			curveImbalance = 800_000 * rem
		}

		// 1. Coinbase CLOB
		out = append(out, domain.VenueBookSnapshot{
			Venue:       domain.VenueCoinbase,
			VenueType:   domain.VenueTypeCEXCLOB,
			Pair:        domain.PairRLUSDUSDC,
			FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
			TimestampMs: ts,
			Sequence:    seq,
			Bids: []domain.PriceLevel{
				{Price: fixed.MustFromFloat(mid - 0.00004), Qty: fixed.MustFromFloat(450_000)},
				{Price: fixed.MustFromFloat(mid - 0.00010), Qty: fixed.MustFromFloat(1_000_000)},
			},
			Asks: []domain.PriceLevel{
				{Price: fixed.MustFromFloat(mid + 0.00004), Qty: fixed.MustFromFloat(450_000)},
				{Price: fixed.MustFromFloat(mid + 0.00010), Qty: fixed.MustFromFloat(1_000_000)},
			},
		})

		// 2. Kraken CLOB — intentionally stalls during ticks 10..19 (2500ms outage!)
		if tick < 10 || tick >= 20 {
			out = append(out, domain.VenueBookSnapshot{
				Venue:       domain.VenueKraken,
				VenueType:   domain.VenueTypeCEXCLOB,
				Pair:        domain.PairRLUSDUSDC,
				FeeSchedule: domain.FeeSchedule{TakerFeePpm: 250},
				TimestampMs: ts,
				Sequence:    seq,
				Bids: []domain.PriceLevel{
					{Price: fixed.MustFromFloat(mid - 0.00005), Qty: fixed.MustFromFloat(400_000)},
					{Price: fixed.MustFromFloat(mid - 0.00012), Qty: fixed.MustFromFloat(900_000)},
				},
				Asks: []domain.PriceLevel{
					{Price: fixed.MustFromFloat(mid + 0.00005), Qty: fixed.MustFromFloat(400_000)},
					{Price: fixed.MustFromFloat(mid + 0.00012), Qty: fixed.MustFromFloat(900_000)},
				},
			})
		}

		// 3. XRPL Native CLOB
		out = append(out, domain.VenueBookSnapshot{
			Venue:       domain.VenueXRPL,
			VenueType:   domain.VenueTypeDEXCLOB,
			Pair:        domain.PairRLUSDUSDC,
			FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)},
			TimestampMs: ts,
			Sequence:    seq,
			Bids: []domain.PriceLevel{
				{Price: fixed.MustFromFloat(mid - 0.00008), Qty: fixed.MustFromFloat(600_000)},
				{Price: fixed.MustFromFloat(mid - 0.00016), Qty: fixed.MustFromFloat(1_200_000)},
			},
			Asks: []domain.PriceLevel{
				{Price: fixed.MustFromFloat(mid + 0.00008), Qty: fixed.MustFromFloat(600_000)},
				{Price: fixed.MustFromFloat(mid + 0.00016), Qty: fixed.MustFromFloat(1_200_000)},
			},
		})

		// 4. Curve StableSwap (imbalanced during stress shock)
		if curveSnap, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
			Pair:         domain.PairRLUSDUSDC,
			ReserveBase:  25_000_000 + curveImbalance,
			ReserveQuote: 25_000_000 - curveImbalance,
			Amp:          1000,
			RateScale:    mid,
			FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
			SliceSizes:   []float64{100_000, 500_000, 1_500_000},
			TimestampMs:  ts,
			Sequence:     seq,
		}); err == nil {
			out = append(out, curveSnap)
		}

		// 5. Uniswap v3 Concentrated Liquidity
		if uniSnap, err := orderbook.DiscretizeUniswapV3(orderbook.UniswapV3PoolParams{
			Pair:         domain.PairRLUSDUSDC,
			CurrentPrice: mid,
			Bands: []orderbook.UniswapV3Band{
				{PriceLower: mid - 0.0010, PriceUpper: mid + 0.0010, Liquidity: 750_000_000},
				{PriceLower: mid - 0.0060, PriceUpper: mid + 0.0060, Liquidity: 180_000_000},
			},
			FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(3.00)},
			SliceSizes:  []float64{100_000, 500_000, 1_500_000},
			TimestampMs: ts,
			Sequence:    seq,
		}); err == nil {
			out = append(out, uniSnap)
		}
	}
	return out
}
