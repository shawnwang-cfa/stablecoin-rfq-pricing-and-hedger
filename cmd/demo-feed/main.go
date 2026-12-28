// Command demo-feed runs Phase 2 (v0.2.0): async multi-venue ingestion with
// conflating queues and staleness circuit breaking in deterministic replay mode
// (--mode=replay) or live public endpoint mode (--mode=live).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/feeds"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/replay"
)

func main() {
	mode := flag.String("mode", "replay", "feed mode: replay (offline deterministic) or live (public APIs)")
	flag.Parse()

	fmt.Println("================================================================================")
	fmt.Printf("  stablecoin-rfq-pricing-and-hedger  |  v0.2.0 Async Feed Pipeline (%s)\n", *mode)
	fmt.Println("================================================================================")

	if *mode == "live" {
		runLive()
		return
	}
	runReplay()
}

func runReplay() {
	baseTs := int64(1_700_000_000_000)
	tape := replay.GenerateInstitutionalTape(baseTs, 250)
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 1200})

	lastPrintedTick := -1
	pipe := feeds.NewIngestPipeline(mgr, feeds.PipelineConfig{
		OnSnapshot: func(s domain.VenueBookSnapshot) {
			tick := int((s.TimestampMs - baseTs) / 250)
			if tick == lastPrintedTick || tick%5 != 0 {
				return
			}
			book, ok := mgr.Get(domain.PairRLUSDUSDC)
			if !ok {
				return
			}
			depth := book.Depth(s.TimestampMs, 3)
			health := book.Health(s.TimestampMs)
			if depth.Top.BestBid == 0 || depth.Top.BestAsk == 0 {
				return
			}
			lastPrintedTick = tick
			fmt.Printf("  [Tick %02d | t+%4dms] Active=%d Stale=%v | Bid=%s (%-10s) Ask=%s (%-10s) | Spread=%s\n",
				tick,
				s.TimestampMs-baseTs,
				len(health.ActiveVenues),
				health.StaleVenues,
				fixed.Format(depth.Top.BestBid, 6), depth.Top.BestBidVenue,
				fixed.Format(depth.Top.BestAsk, 6), depth.Top.BestAskVenue,
				fixed.FormatBps(depth.Top.SpreadPpm),
			)
		},
	})

	start := time.Now()
	src := &replay.Feed{VenueName: "INSTITUTIONAL_TAPE", Snapshots: tape, Speed: 100.0}
	if err := pipe.Run(context.Background(), src); err != nil {
		log.Fatal(err)
	}
	elapsed := time.Since(start)
	stats := pipe.Stats()
	fmt.Printf("\n  Pipeline Stats: received=%d applied=%d coalesced_drops=%d ooo_drops=%d elapsed=%s\n",
		stats.Received, stats.Applied, stats.CoalescedDrops, stats.OutOfOrderDrops, elapsed.Round(time.Microsecond))
}

func runLive() {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 3000})
	pipe := feeds.NewIngestPipeline(mgr, feeds.PipelineConfig{
		InitialBackoff: 500 * time.Millisecond,
		MaxBackoff:     2 * time.Second,
		OnSnapshot: func(s domain.VenueBookSnapshot) {
			book, _ := mgr.Get(s.Pair)
			d := book.Depth(time.Now().UnixMilli(), 3)
			fmt.Printf("  [LIVE %-10s] %s Bid=%s Ask=%s Spread=%s\n",
				s.Venue, s.Pair, fixed.Format(d.Top.BestBid, 6), fixed.Format(d.Top.BestAsk, 6), fixed.FormatBps(d.Top.SpreadPpm))
		},
	})

	cb := &feeds.CoinbaseRESTFeed{
		ProductID:    "USDC-USD",
		Pair:         domain.PairUSDCUSD,
		Fees:         domain.FeeSchedule{TakerFeePpm: 200},
		PollInterval: 1500 * time.Millisecond,
	}
	kr := &feeds.KrakenWSFeed{
		Symbol: "USDC/USD",
		Pair:   domain.PairUSDCUSD,
		Fees:   domain.FeeSchedule{TakerFeePpm: 200},
		Depth:  10,
	}
	_ = pipe.Run(ctx, cb, kr)
	stats := pipe.Stats()
	fmt.Printf("\n  Live Stats: received=%d applied=%d reconnects=%d errors=%d\n",
		stats.Received, stats.Applied, stats.Reconnects, stats.Errors)
}
