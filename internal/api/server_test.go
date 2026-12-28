package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
)

func TestRFQAPIEndToEnd(t *testing.T) {
	now := int64(1_700_000_000_000)
	clock := func() int64 { return now }

	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: clock})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	inv := inventory.NewLedger(nil, nil)
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), nil)
	eng, err := rfq.NewEngine(p, inv, rfq.EngineConfig{DefaultTTLMs: 2000, Clock: clock})
	if err != nil {
		t.Fatalf("NewEngine error: %v", err)
	}
	srv := NewServer(mgr, inv, eng, clock)

	// 1. POST /v1/rfq/quote
	qBody := []byte(`{"client_id":"GALAXY_OTC","client_tier":"TIER1_BANK","pair":"RLUSD/USDC","side":"BUY","base_qty":500000,"ttl_ms":2000}`)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/rfq/quote", bytes.NewReader(qBody)))
	if rr.Code != http.StatusOK {
		t.Fatalf("quote status=%d body=%s", rr.Code, rr.Body.String())
	}
	var sq rfq.SignedQuote
	if err := json.Unmarshal(rr.Body.Bytes(), &sq); err != nil {
		t.Fatalf("unmarshal signed quote: %v", err)
	}
	if sq.SignatureHex == "" {
		t.Fatalf("expected non-empty Ed25519 signature")
	}

	// 2. POST /v1/rfq/execute -> 200 OK
	now += 400
	execBytes, _ := json.Marshal(sq)
	rrExec := httptest.NewRecorder()
	srv.ServeHTTP(rrExec, httptest.NewRequest(http.MethodPost, "/v1/rfq/execute", bytes.NewReader(execBytes)))
	if rrExec.Code != http.StatusOK {
		t.Fatalf("execute status=%d body=%s", rrExec.Code, rrExec.Body.String())
	}

	// 3. Replay POST /v1/rfq/execute -> 409 Conflict
	rrReplay := httptest.NewRecorder()
	srv.ServeHTTP(rrReplay, httptest.NewRequest(http.MethodPost, "/v1/rfq/execute", bytes.NewReader(execBytes)))
	if rrReplay.Code != http.StatusConflict {
		t.Fatalf("replay status=%d, want 409", rrReplay.Code)
	}

	// 4. GET /metrics & GET /v1/book/RLUSD/USDC
	rrMet := httptest.NewRecorder()
	srv.ServeHTTP(rrMet, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rrMet.Code != http.StatusOK || !bytes.Contains(rrMet.Body.Bytes(), []byte("rfq_quotes_executed_total 1")) {
		t.Fatalf("unexpected metrics response: code=%d body=%s", rrMet.Code, rrMet.Body.String())
	}
	rrBook := httptest.NewRecorder()
	srv.ServeHTTP(rrBook, httptest.NewRequest(http.MethodGet, "/v1/book/RLUSD/USDC", nil))
	if rrBook.Code != http.StatusOK {
		t.Fatalf("book status=%d body=%s", rrBook.Code, rrBook.Body.String())
	}
}
