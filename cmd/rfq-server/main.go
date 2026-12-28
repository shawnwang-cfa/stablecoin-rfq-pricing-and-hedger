// Command rfq-server starts the institutional OTC RFQ HTTP server backed by
// multi-venue consolidated books (RLUSD/USDC, EURC/USDC, USDC/CAD -> enabling
// synthetic EURC/CAD), Avellaneda-Stoikov pricing, and Ed25519 Signed Quotes.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/api"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	flag.Parse()

	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 60_000})
	seedBooks(mgr, time.Now().UnixMilli())

	// Periodic heartbeat refresher for demo server so seeded books stay fresh.
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for range t.C {
			seedBooks(mgr, time.Now().UnixMilli())
		}
	}()

	inv := inventory.NewLedger(nil, nil)
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), nil)
	eng, err := rfq.NewEngine(p, inv, rfq.EngineConfig{DefaultTTLMs: 2500})
	if err != nil {
		log.Fatal(err)
	}
	srv := api.NewServer(mgr, inv, eng, nil)

	log.Printf("stablecoin-rfq-pricing-and-hedger listening on %s (Ed25519 pubkey=%s)", *addr, eng.PublicKeyHex()[:16]+"...")
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Fatal(httpSrv.ListenAndServe())
}

func seedBooks(mgr *orderbook.BookManager, now int64) {
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
		TimestampMs: now,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99996), Qty: fixed.MustFromFloat(2_000_000)}, {Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00004), Qty: fixed.MustFromFloat(2_000_000)}, {Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	if curveSnap, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  25_000_000,
		ReserveQuote: 25_000_000,
		Amp:          1000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  now,
	}); err == nil {
		_ = mgr.UpdateSnapshot(curveSnap)
	}
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350},
		TimestampMs: now,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08390), Qty: fixed.MustFromFloat(3_000_000)}, {Price: fixed.MustFromFloat(1.08360), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(3_000_000)}, {Price: fixed.MustFromFloat(1.08445), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairUSDCCAD,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
		TimestampMs: now,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39200), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39240), Qty: fixed.MustFromFloat(5_000_000)}},
	})
}
