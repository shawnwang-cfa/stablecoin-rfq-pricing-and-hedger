// Command sim-export executes a 1,000-RFQ institutional trading-day simulation
// through the real Go pricing, VPIN/Markout defense, and Convex SOR hedging
// engines, exporting structured telemetry JSON for Python report & SVG generation.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand"
	"os"
	"path/filepath"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/hedger"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/sor"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/toxicity"
)

type stepPoint struct {
	Step              int     `json:"step"`
	Regime            string  `json:"regime"`
	MidPrice          float64 `json:"mid_price"`
	FullCumPnLUSD     float64 `json:"full_cum_pnl_usd"`
	NaiveCumPnLUSD    float64 `json:"naive_cum_pnl_usd"`
	InventoryDevM     float64 `json:"inventory_dev_m"`
	SkewBps           float64 `json:"skew_bps"`
	VPIN              float64 `json:"vpin"`
	QuotedSpreadBps   float64 `json:"quoted_spread_bps"`
}

type clipComparison struct {
	ClipUSD            float64 `json:"clip_usd"`
	SORImpactBps       float64 `json:"sor_impact_bps"`
	SingleCEXImpactBps float64 `json:"single_cex_impact_bps"`
	SavingsBps         float64 `json:"savings_bps"`
	SavingsUSD         float64 `json:"savings_usd"`
}

type simExport struct {
	TotalRFQs          int              `json:"total_rfqs"`
	FullFills          int              `json:"full_fills"`
	NaiveFills         int              `json:"naive_fills"`
	SnipesDeflected    int              `json:"snipes_deflected"`
	FullTotalPnLUSD    float64          `json:"full_total_pnl_usd"`
	NaiveTotalPnLUSD   float64          `json:"naive_total_pnl_usd"`
	DefenseGainUSD     float64          `json:"defense_gain_usd"`
	InternalizedVolUSD float64          `json:"internalized_vol_usd"`
	TotalSORSavingsUSD float64          `json:"total_sor_savings_usd"`
	ExternalHedges     int              `json:"external_hedges"`
	PeakVPIN           float64          `json:"peak_vpin"`
	MaxAbsInvDevM      float64          `json:"max_abs_inv_dev_m"`
	SniperMarkoutBps   float64          `json:"sniper_markout_bps"`
	Series             []stepPoint      `json:"series"`
	SORClips           []clipComparison `json:"sor_clips"`
}

func main() {
	outPath := flag.String("out", "analytics/sim_results.json", "output JSON telemetry path")
	flag.Parse()

	res := runFullDaySimulation(1000)

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		log.Fatal(err)
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*outPath, b, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Exported 1,000-RFQ simulation telemetry to %s (Full PnL=$%.2f vs Naive=$%.2f, SOR Saved=$%.2f)\n",
		*outPath, res.FullTotalPnLUSD, res.NaiveTotalPnLUSD, res.TotalSORSavingsUSD)
}

func runFullDaySimulation(n int) simExport {
	rng := rand.New(rand.NewSource(20261227))
	now := int64(1_700_000_000_000)

	// Full defended desk (AS skew + VPIN/Markout + Internalization + Convex SOR)
	fullMgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000, Clock: func() int64 { return now }})
	fullInv := inventory.NewLedger(nil, nil)
	vpin := toxicity.NewVPINCalculator(450_000, 14, 0.0005)
	mt := toxicity.NewMarkoutTracker([]int64{1_000, 5_000})
	guard := toxicity.NewDynamicGuard(vpin, mt, toxicity.DefaultGuardConfig())
	fullPricer := pricer.NewPricer(fullMgr, fullInv, pricer.DefaultModelParams(), guard)
	fullRouter := sor.NewRouter(fullMgr, sor.RouterConfig{AMMMEVBufferPpm: 15})
	fullHedger := hedger.NewAutoHedger(fullRouter, fullInv, &hedger.SimulatedExecutor{}, hedger.Config{
		InternalizeThreshold: fixed.MustFromFloat(500_000),
		MaxWaterfallRounds:   3,
	})
	fullEng, _ := rfq.NewEngine(fullPricer, fullInv, rfq.EngineConfig{
		DefaultTTLMs: 2500,
		Clock:        func() int64 { return now },
		OnFill: func(rec rfq.FillReceipt) {
			mt.OnFill(rec)
			vpin.RecordSignedVolume(rec.Side, fixed.ToFloat(rec.BaseQty))
			_, _ = fullHedger.OnClientFill(rec)
		},
	})

	// Naive baseline desk (no skew, no VPIN/markout guard)
	naiveMgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000, Clock: func() int64 { return now }})
	naiveInv := inventory.NewLedger(nil, nil)
	naiveParams := pricer.DefaultModelParams()
	naiveParams.MaxSkewPpm = 0
	naivePricer := pricer.NewPricer(naiveMgr, naiveInv, naiveParams, nil)
	naiveEng, _ := rfq.NewEngine(naivePricer, naiveInv, rfq.EngineConfig{
		DefaultTTLMs: 2500,
		Clock:        func() int64 { return now },
	})

	mid := 1.00000
	var fullCumPnL, naiveCumPnL, peakVPIN, maxAbsInv float64
	var fullFills, naiveFills, snipesDeflected int
	series := make([]stepPoint, 0, n/5+1)

	for i := 1; i <= n; i++ {
		now += 5_000
		regime := "Normal"
		sniperProb := 0.12
		shockDrift := 0.0
		if i > 350 && i <= 650 {
			regime = "Depeg & Toxic Shock"
			sniperProb = 0.42
			// Mean-reverting depeg dip centered around step 500 (-24 bps).
			dist := math.Abs(float64(i-500)) / 150.0
			targetMid := 1.00000 - 0.0024*(1.0-dist)
			shockDrift = (targetMid - mid) * 0.25
		} else if i > 650 {
			regime = "Recovery"
			sniperProb = 0.10
			shockDrift = (1.00000 - mid) * 0.15
		}

		seedSimVenues(fullMgr, mid, now)
		seedSimVenues(naiveMgr, mid, now)
		mt.ObserveMid(domain.PairRLUSDUSDC, fixed.MustFromFloat(mid), now)

		isSniper := rng.Float64() < sniperProb
		clientID := "CORP_TREASURY"
		tier := pricer.TierCorpTreasury
		clip := 150_000.0 + float64(rng.Intn(4))*100_000.0
		var side domain.Side
		var jump float64

		if isSniper {
			clientID = "TOXIC_HFT_FUND"
			tier = pricer.Tier1Bank
			clip = 400_000.0
			if regime == "Depeg & Toxic Shock" && i < 500 {
				side = domain.SideSell
				jump = -0.00065
			} else {
				side = domain.SideBuy
				jump = +0.00065
			}
		} else {
			if rng.Intn(2) == 0 {
				side = domain.SideBuy
			} else {
				side = domain.SideSell
			}
			jump = shockDrift + (rng.Float64()-0.5)*0.00008
		}

		nextMid := mid + jump
		if nextMid > 1.0035 {
			nextMid = 1.0035
		}
		if nextMid < 0.9965 {
			nextMid = 0.9965
		}

		// 1. Evaluate Full Defended Desk
		var lastSkewBps, lastSpreadBps float64
		sqFull, errF := fullEng.RequestQuote(pricer.PriceRequest{
			ClientID: clientID, ClientTier: tier, Pair: domain.PairRLUSDUSDC,
			Side: side, BaseQty: fixed.MustFromFloat(clip), NowMs: now,
		}, 2500)
		if errF != nil {
			if isSniper {
				snipesDeflected++
			}
		} else {
			lastSkewBps = float64(sqFull.InventorySkewPpm) / 100.0
			lastSpreadBps = float64(sqFull.HalfSpreadPpm+sqFull.TierMarkupPpm) / 100.0
			qPx := fixed.ToFloat(sqFull.QuotePrice)
			sniperTakes := !isSniper || (side == domain.SideBuy && qPx < nextMid) || (side == domain.SideSell && qPx > nextMid)
			if !sniperTakes {
				snipesDeflected++
			} else if _, e := fullEng.ExecuteQuote(sqFull, now+150); e == nil {
				fullFills++
				if side == domain.SideBuy {
					fullCumPnL += (qPx - nextMid) * clip
				} else {
					fullCumPnL += (nextMid - qPx) * clip
				}
			}
		}

		// 2. Evaluate Naive Baseline Desk
		sqNaive, errN := naiveEng.RequestQuote(pricer.PriceRequest{
			ClientID: clientID, ClientTier: tier, Pair: domain.PairRLUSDUSDC,
			Side: side, BaseQty: fixed.MustFromFloat(clip), NowMs: now,
		}, 2500)
		if errN == nil {
			qPx := fixed.ToFloat(sqNaive.QuotePrice)
			sniperTakes := !isSniper || (side == domain.SideBuy && qPx < nextMid) || (side == domain.SideSell && qPx > nextMid)
			if sniperTakes {
				if _, e := naiveEng.ExecuteQuote(sqNaive, now+150); e == nil {
					naiveFills++
					if side == domain.SideBuy {
						naiveCumPnL += (qPx - nextMid) * clip
					} else {
						naiveCumPnL += (nextMid - qPx) * clip
					}
					// Reset naive inventory drift when near cap so baseline runs all 1000 RFQs fairly.
					if math.Abs(fixed.ToFloat(naiveInv.NetDeviation(domain.RLUSD))) > 5_000_000 {
						naiveInv = inventory.NewLedger(nil, nil)
						naivePricer = pricer.NewPricer(naiveMgr, naiveInv, naiveParams, nil)
						naiveEng, _ = rfq.NewEngine(naivePricer, naiveInv, rfq.EngineConfig{DefaultTTLMs: 2500, Clock: func() int64 { return now }})
					}
				}
			}
		}

		vScore := vpin.Score()
		if vScore > peakVPIN {
			peakVPIN = vScore
		}
		invDevM := fixed.ToFloat(fullInv.NetDeviation(domain.RLUSD)) / 1_000_000.0
		if math.Abs(invDevM) > maxAbsInv {
			maxAbsInv = math.Abs(invDevM)
		}

		if i%5 == 0 || i == 1 || i == n {
			series = append(series, stepPoint{
				Step:            i,
				Regime:          regime,
				MidPrice:        mid,
				FullCumPnLUSD:   math.Round(fullCumPnL*100) / 100,
				NaiveCumPnLUSD:  math.Round(naiveCumPnL*100) / 100,
				InventoryDevM:   math.Round(invDevM*1000) / 1000,
				SkewBps:         math.Round(lastSkewBps*100) / 100,
				VPIN:            math.Round(vScore*1000) / 1000,
				QuotedSpreadBps: math.Round(lastSpreadBps*100) / 100,
			})
		}
		mid = nextMid
	}

	// Flush any residual unhedged balance at EOD.
	_, _ = fullHedger.FlushHedge(domain.PairRLUSDUSDC, now)
	hSum := fullHedger.Summary()

	// Benchmark SOR vs Single-Venue CEX across institutional clip sizes on EURC/USDC.
	sorClips := computeSORClipComparisons(now)

	return simExport{
		TotalRFQs:          n,
		FullFills:          fullFills,
		NaiveFills:         naiveFills,
		SnipesDeflected:    snipesDeflected,
		FullTotalPnLUSD:    math.Round(fullCumPnL*100) / 100,
		NaiveTotalPnLUSD:   math.Round(naiveCumPnL*100) / 100,
		DefenseGainUSD:     math.Round((fullCumPnL-naiveCumPnL)*100) / 100,
		InternalizedVolUSD: math.Round(fixed.ToFloat(hSum.InternalizedBaseQty)*100) / 100,
		TotalSORSavingsUSD: math.Round(fixed.ToFloat(hSum.TotalSORSavings)*100) / 100,
		ExternalHedges:     hSum.ExternalHedgesCount,
		PeakVPIN:           math.Round(peakVPIN*1000) / 1000,
		MaxAbsInvDevM:      math.Round(maxAbsInv*1000) / 1000,
		SniperMarkoutBps:   float64(mt.Scorecard("TOXIC_HFT_FUND").AdverseSelectionPpm) / 100.0,
		Series:             series,
		SORClips:           sorClips,
	}
}

func seedSimVenues(mgr *orderbook.BookManager, mid float64, now int64) {
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 250}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(mid - 0.00004), Qty: fixed.MustFromFloat(1_200_000)}, {Price: fixed.MustFromFloat(mid - 0.00010), Qty: fixed.MustFromFloat(3_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(mid + 0.00004), Qty: fixed.MustFromFloat(1_200_000)}, {Price: fixed.MustFromFloat(mid + 0.00010), Qty: fixed.MustFromFloat(3_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueXRPL, VenueType: domain.VenueTypeDEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(mid - 0.00008), Qty: fixed.MustFromFloat(1_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(mid + 0.00008), Qty: fixed.MustFromFloat(1_000_000)}},
	})
	if c, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairRLUSDUSDC, ReserveBase: 25_000_000, ReserveQuote: 25_000_000, Amp: 1000, RateScale: mid,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		SliceSizes:  []float64{100_000, 500_000, 1_500_000, 3_000_000}, TimestampMs: now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(c)
	}
}

func computeSORClipComparisons(now int64) []clipComparison {
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000, Clock: func() int64 { return now }})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350}, TimestampMs: now,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(800_000)},
			{Price: fixed.MustFromFloat(1.08455), Qty: fixed.MustFromFloat(1_700_000)},
			{Price: fixed.MustFromFloat(1.08520), Qty: fixed.MustFromFloat(3_500_000)},
		},
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08385), Qty: fixed.MustFromFloat(2_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueKraken, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08420), Qty: fixed.MustFromFloat(800_000)},
			{Price: fixed.MustFromFloat(1.08465), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(1.08535), Qty: fixed.MustFromFloat(3_000_000)},
		},
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08380), Qty: fixed.MustFromFloat(2_000_000)}},
	})
	if c, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairEURCUSDC, ReserveBase: 15_000_000, ReserveQuote: 15_000_000 * 1.0840, Amp: 400, RateScale: 1.0840,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)}, TimestampMs: now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(c)
	}
	if u, err := orderbook.DiscretizeUniswapV3(orderbook.UniswapV3PoolParams{
		Pair: domain.PairEURCUSDC, CurrentPrice: 1.08405,
		Bands:       []orderbook.UniswapV3Band{{PriceLower: 1.0810, PriceUpper: 1.0870, Liquidity: 350_000_000}},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 400, FixedGasQuote: fixed.MustFromFloat(3.00)}, TimestampMs: now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(u)
	}

	r := sor.NewRouter(mgr, sor.RouterConfig{AMMMEVBufferPpm: 15})
	mid := 1.08400
	clips := []float64{100_000, 500_000, 1_000_000, 2_000_000, 5_000_000}
	out := make([]clipComparison, 0, len(clips))

	for _, c := range clips {
		plan, err := r.Route(domain.PairEURCUSDC, domain.SideBuy, fixed.MustFromFloat(c), now, nil)
		if err != nil {
			continue
		}
		sorImp := ((fixed.ToFloat(plan.ExpectedAllInVWAP) - mid) / mid) * 10_000.0
		singleImp := ((fixed.ToFloat(plan.SingleVenueAllInVWAP) - mid) / mid) * 10_000.0
		if singleImp < sorImp {
			singleImp = sorImp
		}
		out = append(out, clipComparison{
			ClipUSD:            c,
			SORImpactBps:       math.Round(sorImp*100) / 100,
			SingleCEXImpactBps: math.Round(singleImp*100) / 100,
			SavingsBps:         math.Round(float64(plan.SavingsPpm)) / 100.0,
			SavingsUSD:         math.Round(fixed.ToFloat(plan.SavingsQuote)*100) / 100,
		})
	}
	return out
}
