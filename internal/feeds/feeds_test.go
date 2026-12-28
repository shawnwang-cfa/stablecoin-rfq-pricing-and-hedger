package feeds

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

func TestParseCoinbaseL2(t *testing.T) {
	payload := []byte(`{
		"sequence": 99001,
		"bids": [["0.99995", "400000.00", 3], ["0.99990", "850000.00", 5]],
		"asks": [["1.00005", "350000.00", 2], ["1.00010", "900000.00", 4]]
	}`)
	snap, err := ParseCoinbaseL2(payload, domain.PairUSDCUSD, domain.FeeSchedule{TakerFeePpm: 300}, 1_700_000_000_000, 1)
	if err != nil {
		t.Fatalf("ParseCoinbaseL2 error: %v", err)
	}
	if snap.Sequence != 99001 || len(snap.Bids) != 2 || len(snap.Asks) != 2 {
		t.Fatalf("unexpected coinbase snapshot: seq=%d bids=%d asks=%d", snap.Sequence, len(snap.Bids), len(snap.Asks))
	}
	if snap.Bids[0].Price != fixed.MustFromFloat(0.99995) {
		t.Fatalf("bid0 = %s, want 0.99995", fixed.Format(snap.Bids[0].Price, 5))
	}
}

func TestParseKrakenV2Book(t *testing.T) {
	payload := []byte(`{
		"channel": "book",
		"type": "snapshot",
		"data": [{
			"symbol": "EURC/USDC",
			"bids": [{"price": 1.0839, "qty": 250000.0}],
			"asks": [{"price": 1.0842, "qty": 300000.0}]
		}]
	}`)
	snap, err := ParseKrakenV2Book(payload, domain.PairEURCUSDC, domain.FeeSchedule{TakerFeePpm: 250}, 1_700_000_000_000, 42)
	if err != nil {
		t.Fatalf("ParseKrakenV2Book error: %v", err)
	}
	if snap.Venue != domain.VenueKraken || snap.Asks[0].Price != fixed.MustFromFloat(1.0842) {
		t.Fatalf("unexpected kraken snapshot: %+v", snap)
	}
}

func TestParseXRPLBookOffers(t *testing.T) {
	askPayload := []byte(`{
		"result": {
			"ledger_index": 93412055,
			"offers": [{
				"TakerGets": {"currency": "RLUSD", "issuer": "rMxCKbEDwqr76QuheSUMdEGf4B9xJ8m5De", "value": "500000"},
				"TakerPays": {"currency": "USDC", "issuer": "rGm7WCVp9gb4jZHWTEtGUr4dd74z2XuWhE", "value": "500050"}
			}]
		}
	}`)
	bidPayload := []byte(`{
		"result": {
			"ledger_index": 93412055,
			"offers": [{
				"TakerGets": {"currency": "USDC", "issuer": "rGm7WCVp9gb4jZHWTEtGUr4dd74z2XuWhE", "value": "499950"},
				"TakerPays": {"currency": "RLUSD", "issuer": "rMxCKbEDwqr76QuheSUMdEGf4B9xJ8m5De", "value": "500000"}
			}]
		}
	}`)
	snap, err := ParseXRPLBookOffers(askPayload, bidPayload, domain.PairRLUSDUSDC, domain.FeeSchedule{TakerFeePpm: 50}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("ParseXRPLBookOffers error: %v", err)
	}
	if snap.Sequence != 93412055 {
		t.Fatalf("xrpl seq = %d, want 93412055", snap.Sequence)
	}
	if snap.Asks[0].Price != fixed.MustFromFloat(1.0001) {
		t.Fatalf("xrpl ask0 = %s, want 1.0001", fixed.Format(snap.Asks[0].Price, 6))
	}
	if snap.Bids[0].Price != fixed.MustFromFloat(0.9999) {
		t.Fatalf("xrpl bid0 = %s, want 0.9999", fixed.Format(snap.Bids[0].Price, 6))
	}
}

type flakyFeed struct {
	attempts atomic.Int32
}

func (f *flakyFeed) Venue() domain.VenueID { return domain.VenueCoinbase }

func (f *flakyFeed) Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error {
	n := f.attempts.Add(1)
	if n == 1 {
		return errors.New("simulated transient ws disconnect")
	}
	now := time.Now().UnixMilli()
	for seq := uint64(1); seq <= 25; seq++ {
		emit(domain.VenueBookSnapshot{
			Venue:       domain.VenueCoinbase,
			VenueType:   domain.VenueTypeCEXCLOB,
			Pair:        domain.PairRLUSDUSDC,
			FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
			TimestampMs: now,
			Sequence:    seq,
			Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(250_000)}},
			Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(250_000)}},
		})
	}
	return nil
}

func TestIngestPipelineReconnectAndConflation(t *testing.T) {
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 5000})
	pipe := NewIngestPipeline(mgr, PipelineConfig{
		InitialBackoff: 10 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
	})
	src := &flakyFeed{}
	if err := pipe.Run(context.Background(), src); err != nil {
		t.Fatalf("pipe.Run error: %v", err)
	}
	stats := pipe.Stats()
	if stats.Reconnects != 1 {
		t.Fatalf("expected 1 reconnect, got %d", stats.Reconnects)
	}
	if stats.Received != 25 || stats.Applied == 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	book, ok := mgr.Get(domain.PairRLUSDUSDC)
	if !ok {
		t.Fatalf("book not created for RLUSD/USDC")
	}
	if !book.Health(time.Now().UnixMilli()).Healthy {
		t.Fatalf("book expected healthy after reconnect")
	}
}
