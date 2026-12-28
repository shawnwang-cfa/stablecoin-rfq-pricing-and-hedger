package replay

import (
	"bytes"
	"context"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/feeds"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

func TestNDJSONRecordLoadAndStressReplay(t *testing.T) {
	baseTs := int64(1_700_000_000_000)
	tape := GenerateInstitutionalTape(baseTs, 250)
	if len(tape) < 100 {
		t.Fatalf("expected >=100 snapshots in institutional tape, got %d", len(tape))
	}

	var buf bytes.Buffer
	for _, snap := range tape {
		if err := RecordNDJSON(&buf, snap); err != nil {
			t.Fatalf("RecordNDJSON error: %v", err)
		}
	}
	loaded, err := LoadNDJSON(&buf)
	if err != nil {
		t.Fatalf("LoadNDJSON error: %v", err)
	}
	if len(loaded) != len(tape) {
		t.Fatalf("roundtrip count mismatch: got %d want %d", len(loaded), len(tape))
	}

	// Replay tape through IngestPipeline and verify Kraken staleness eviction during ticks 10..19.
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 1200})
	var sawKrakenEvicted bool
	pipe := feeds.NewIngestPipeline(mgr, feeds.PipelineConfig{
		OnSnapshot: func(s domain.VenueBookSnapshot) {
			if book, ok := mgr.Get(s.Pair); ok {
				h := book.Health(s.TimestampMs)
				for _, sv := range h.StaleVenues {
					if sv == domain.VenueKraken {
						sawKrakenEvicted = true
					}
				}
			}
		},
	})
	src := &Feed{VenueName: "INSTITUTIONAL_TAPE", Snapshots: loaded, Speed: 0}
	if err := pipe.Run(context.Background(), src); err != nil {
		t.Fatalf("replay pipeline error: %v", err)
	}
	if !sawKrakenEvicted {
		t.Fatalf("expected Kraken staleness eviction to trigger during shock ticks 10..19")
	}
	book, _ := mgr.Get(domain.PairRLUSDUSDC)
	endHealth := book.Health(loaded[len(loaded)-1].TimestampMs)
	if len(endHealth.ActiveVenues) != 5 || len(endHealth.StaleVenues) != 0 {
		t.Fatalf("expected all 5 venues healthy after recovery, got active=%v stale=%v",
			endHealth.ActiveVenues, endHealth.StaleVenues)
	}
}
