// Command demo-toxic-sim runs an adversarial OTC trading desk simulation
// comparing cumulative desk PnL WITHOUT vs WITH Phase 4 VPIN + Markout defenses
// under simultaneous Benign Corporate Treasury flow and Toxic Arbitrage Snipers.
package main

import (
	"fmt"
	"math/rand"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/toxicity"
)

type simOutcome struct {
	fills          int
	haltedOrAvoid  int
	grossPnLUSD    float64
	sniperPnLUSD   float64
	benignPnLUSD   float64
	finalVPIN      float64
	sniperMarkout  int64
}

func runSimulation(withDefense bool) simOutcome {
	rng := rand.New(rand.NewSource(42))
	now := int64(1_700_000_000_000)

	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000, Clock: func() int64 { return now }})
	inv := inventory.NewLedger(nil, nil)
	vpin := toxicity.NewVPINCalculator(400_000, 12, 0.0005)
	mt := toxicity.NewMarkoutTracker([]int64{1_000, 5_000})

	var guard pricer.Guardrail
	if withDefense {
		guard = toxicity.NewDynamicGuard(vpin, mt, toxicity.DefaultGuardConfig())
	}
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), guard)
	eng, _ := rfq.NewEngine(p, inv, rfq.EngineConfig{
		DefaultTTLMs: 2000,
		Clock:        func() int64 { return now },
		OnFill: func(rec rfq.FillReceipt) {
			mt.OnFill(rec)
			vpin.RecordSignedVolume(rec.Side, fixed.ToFloat(rec.BaseQty))
		},
	})

	mid := 1.00000
	var out simOutcome

	for i := 0; i < 80; i++ {
		now += 5_000
		updateBook(mgr, mid, now)
		mt.ObserveMid(domain.PairRLUSDUSDC, fixed.MustFromFloat(mid), now)

		isSniper := i%3 == 0 // 1/3 toxic snipers, 2/3 benign corporate flow
		clientID := "CORP_TREASURY"
		tier := pricer.TierCorpTreasury
		clip := 200_000.0
		var side domain.Side
		var futureJump float64

		if isSniper {
			clientID = "TOXIC_ARB_FUND"
			tier = pricer.Tier1Bank
			clip = 400_000.0
			// Sniper knows next 5s move (+7 bps) and lifts the desk right before the jump.
			side = domain.SideBuy
			futureJump = 0.00070
		} else {
			if rng.Intn(2) == 0 {
				side = domain.SideBuy
			} else {
				side = domain.SideSell
			}
			futureJump = (rng.Float64() - 0.5) * 0.00010
		}

		sq, err := eng.RequestQuote(pricer.PriceRequest{
			ClientID:   clientID,
			ClientTier: tier,
			Pair:       domain.PairRLUSDUSDC,
			Side:       side,
			BaseQty:    fixed.MustFromFloat(clip),
			NowMs:      now,
		}, 2000)
		if err != nil {
			out.haltedOrAvoid++
			mid = clampPeg(mid + futureJump*0.3)
			continue
		}

		// Realistic sniper behavior: only executes if quoted price is still profitable vs true future mid!
		nextMid := clampPeg(mid + futureJump)
		qPx := fixed.ToFloat(sq.QuotePrice)
		if isSniper && qPx >= nextMid {
			// Guardrail successfully widened spread above sniper's alpha -> sniper backs off!
			out.haltedOrAvoid++
			mid = nextMid
			continue
		}

		_, err = eng.ExecuteQuote(sq, now+200)
		if err != nil {
			out.haltedOrAvoid++
			mid = nextMid
			continue
		}
		out.fills++

		// Mark-to-market desk PnL at t+5s against realized nextMid.
		var tradePnL float64
		if side == domain.SideBuy {
			// Desk sold Base at qPx, marked at nextMid
			tradePnL = (qPx - nextMid) * clip
		} else {
			// Desk bought Base at qPx, marked at nextMid
			tradePnL = (nextMid - qPx) * clip
		}
		out.grossPnLUSD += tradePnL
		if isSniper {
			out.sniperPnLUSD += tradePnL
		} else {
			out.benignPnLUSD += tradePnL
		}
		mid = nextMid
	}

	out.finalVPIN = vpin.Score()
	out.sniperMarkout = mt.Scorecard("TOXIC_ARB_FUND").AdverseSelectionPpm
	return out
}

func updateBook(mgr *orderbook.BookManager, mid float64, now int64) {
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150},
		TimestampMs: now,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(mid - 0.00004), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(mid + 0.00004), Qty: fixed.MustFromFloat(5_000_000)}},
	})
}

func clampPeg(p float64) float64 {
	if p > 1.0040 {
		return 1.0000
	}
	if p < 0.9960 {
		return 1.0000
	}
	return p
}

func main() {
	off := runSimulation(false)
	on := runSimulation(true)

	fmt.Println("================================================================================")
	fmt.Println("  stablecoin-rfq-pricing-and-hedger  |  v0.4.0 Toxic Flow Defense Simulation")
	fmt.Println("  80 Institutional RFQs (33% Informed Sniper Flow + 67% Benign Corporate Flow)")
	fmt.Println("================================================================================")
	fmt.Printf("  %-26s | %-18s | %-18s\n", "METRIC", "DEFENSE OFF", "DEFENSE ON (VPIN+MO)")
	fmt.Println("  ------------------------------------------------------------------------")
	fmt.Printf("  %-26s | %-18d | %-18d\n", "Executed Fills", off.fills, on.fills)
	fmt.Printf("  %-26s | %-18d | %-18d\n", "Toxic Snipes Deflected", off.haltedOrAvoid, on.haltedOrAvoid)
	fmt.Printf("  %-26s | $%-17.2f | $%-17.2f\n", "Desk PnL vs Snipers", off.sniperPnLUSD, on.sniperPnLUSD)
	fmt.Printf("  %-26s | $%-17.2f | $%-17.2f\n", "Desk PnL vs Benign Flow", off.benignPnLUSD, on.benignPnLUSD)
	fmt.Printf("  %-26s | $%-17.2f | $%-17.2f\n", "TOTAL DESK PNL (t+5s MTM)", off.grossPnLUSD, on.grossPnLUSD)
	fmt.Printf("  %-26s | %-18s | %-18s\n", "Sniper Adverse Selection", fixed.FormatBps(off.sniperMarkout), fixed.FormatBps(on.sniperMarkout))
	fmt.Printf("\n  Net PnL Saved by VPIN + Markout Guardrail: +$%.2f\n", on.grossPnLUSD-off.grossPnLUSD)
}
