// Command rfq-server starts the full v1.0.0 institutional OTC RFQ pricing,
// toxic-flow defense (VPIN + Markout), Ed25519 Signed Firm Quote, Convex SOR,
// Auto-Hedger, and Prometheus observability server.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/api"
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

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	flag.Parse()

	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000})
	seedBooks(mgr, time.Now().UnixMilli())

	inv := inventory.NewLedger(nil, nil)
	vpin := toxicity.NewVPINCalculator(400_000, 12, 0.0005)
	mt := toxicity.NewMarkoutTracker(toxicity.DefaultMarkoutHorizonsMs)
	guard := toxicity.NewDynamicGuard(vpin, mt, toxicity.DefaultGuardConfig())

	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), guard)
	router := sor.NewRouter(mgr, sor.RouterConfig{AMMMEVBufferPpm: 15})
	autoHedger := hedger.NewAutoHedger(router, inv, &hedger.SimulatedExecutor{}, hedger.Config{
		InternalizeThreshold: fixed.MustFromFloat(250_000),
		MaxWaterfallRounds:   3,
	})

	eng, err := rfq.NewEngine(p, inv, rfq.EngineConfig{
		DefaultTTLMs: 2500,
		OnFill: func(rec rfq.FillReceipt) {
			mt.OnFill(rec)
			vpin.RecordSignedVolume(rec.Side, fixed.ToFloat(rec.BaseQty))
			if hx, herr := autoHedger.OnClientFill(rec); herr != nil {
				log.Printf("auto-hedge warning for %s: %v", rec.FillID, herr)
			} else if hx != nil {
				log.Printf("auto-hedged %s %s %s @ %s (saved $%s vs %s)",
					hx.DeskSide, fixed.Format(hx.FilledBaseQty, 0), hx.Pair,
					fixed.Format(hx.RealizedAllInVWAP, 6), fixed.Format(hx.SORSavingsVsSingle, 2), hx.SingleVenueBaseline)
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}

	// Periodic heartbeat refresher & markout mid-price observer.
	go func() {
		t := time.NewTicker(1 * time.Second)
		defer t.Stop()
		for range t.C {
			now := time.Now().UnixMilli()
			seedBooks(mgr, now)
			for _, pair := range []domain.Pair{domain.PairRLUSDUSDC, domain.PairEURCUSDC, domain.PairUSDCCAD} {
				if b, ok := mgr.Get(pair); ok {
					d := b.Depth(now, 1)
					if d.Top.MidPrice > 0 {
						mt.ObserveMid(pair, d.Top.MidPrice, now)
					}
				}
			}
		}
	}()

	srv := api.NewServer(mgr, inv, eng, nil)
	srv.SetMetricsProvider(func() string {
		sum := autoHedger.Summary()
		return fmt.Sprintf(
			"# HELP rfq_vpin_score Current rolling VPIN order-flow toxicity score in [0,1].\n"+
				"# TYPE rfq_vpin_score gauge\n"+
				"rfq_vpin_score %.6f\n"+
				"# HELP rfq_hedger_external_hedges_total Total external SOR hedge waves dispatched.\n"+
				"# TYPE rfq_hedger_external_hedges_total counter\n"+
				"rfq_hedger_external_hedges_total %d\n"+
				"# HELP rfq_hedger_internalized_base_units Cumulative base volume netted internally.\n"+
				"# TYPE rfq_hedger_internalized_base_units counter\n"+
				"rfq_hedger_internalized_base_units %.2f\n"+
				"# HELP rfq_hedger_sor_savings_quote Cumulative quote currency saved by SOR vs best single venue.\n"+
				"# TYPE rfq_hedger_sor_savings_quote counter\n"+
				"rfq_hedger_sor_savings_quote %.2f\n"+
				"# HELP rfq_desk_net_realized_pnl_quote Cumulative gross spread capture minus hedge slippage.\n"+
				"# TYPE rfq_desk_net_realized_pnl_quote gauge\n"+
				"rfq_desk_net_realized_pnl_quote %.2f\n",
			vpin.Score(),
			sum.ExternalHedgesCount,
			fixed.ToFloat(sum.InternalizedBaseQty),
			fixed.ToFloat(sum.TotalSORSavings),
			fixed.ToFloat(sum.NetRealizedPnLQuote),
		)
	})

	log.Printf("stablecoin-rfq-pricing-and-hedger v1.0.0 listening on %s (Ed25519 pubkey=%s...)", *addr, eng.PublicKeyHex()[:16])
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Fatal(httpSrv.ListenAndServe())
}

func seedBooks(mgr *orderbook.BookManager, now int64) {
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99996), Qty: fixed.MustFromFloat(2_000_000)}, {Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00004), Qty: fixed.MustFromFloat(2_000_000)}, {Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueXRPL, VenueType: domain.VenueTypeDEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99991), Qty: fixed.MustFromFloat(1_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00009), Qty: fixed.MustFromFloat(1_000_000)}},
	})
	if c1, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairRLUSDUSDC, ReserveBase: 25_000_000, ReserveQuote: 25_000_000, Amp: 1000,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)}, TimestampMs: now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(c1)
	}
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08390), Qty: fixed.MustFromFloat(3_000_000)}, {Price: fixed.MustFromFloat(1.08360), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(3_000_000)}, {Price: fixed.MustFromFloat(1.08445), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	if c2, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairEURCUSDC, ReserveBase: 15_000_000, ReserveQuote: 15_000_000 * 1.0840, Amp: 400, RateScale: 1.0840,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)}, TimestampMs: now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(c2)
	}
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueKraken, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairUSDCCAD,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39200), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39240), Qty: fixed.MustFromFloat(5_000_000)}},
	})
}
