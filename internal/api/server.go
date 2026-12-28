// Package api exposes institutional HTTP REST endpoints for querying the
// Consolidated L2 Order Book, inspecting multi-currency inventory, requesting
// Ed25519-signed firm OTC quotes, executing signed quotes, and exporting
// Prometheus-compatible telemetry.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
)

// Server wires HTTP routes to the ConsolidatedBook manager, Inventory Ledger, and RFQ Engine.
type Server struct {
	books       *orderbook.BookManager
	inv         *inventory.Ledger
	rfqEngine   *rfq.Engine
	clock       func() int64
	extraMetric func() string
	mux         *http.ServeMux
}

// NewServer constructs the institutional RFQ HTTP API handler.
func NewServer(
	books *orderbook.BookManager,
	inv *inventory.Ledger,
	engine *rfq.Engine,
	clock func() int64,
) *Server {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	s := &Server{
		books:     books,
		inv:       inv,
		rfqEngine: engine,
		clock:     clock,
		mux:       http.NewServeMux(),
	}
	s.routes()
	return s
}

// SetMetricsProvider attaches an optional custom Prometheus text exporter (Phase 6).
func (s *Server) SetMetricsProvider(fn func() string) {
	s.extraMetric = fn
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /v1/inventory", s.handleInventory)
	s.mux.HandleFunc("GET /v1/book/{base}/{quote}", s.handleBook)
	s.mux.HandleFunc("POST /v1/rfq/quote", s.handleRequestQuote)
	s.mux.HandleFunc("POST /v1/rfq/execute", s.handleExecuteQuote)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":         "ok",
		"signer_pubkey":  s.rfqEngine.PublicKeyHex(),
		"quotes_issued":  s.rfqEngine.IssuedCount.Load(),
		"quotes_filled":  s.rfqEngine.ExecutedCount.Load(),
		"quotes_expired": s.rfqEngine.ExpiredCount.Load(),
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP rfq_quotes_issued_total Total Ed25519 firm quotes issued.\n")
	fmt.Fprintf(&b, "# TYPE rfq_quotes_issued_total counter\n")
	fmt.Fprintf(&b, "rfq_quotes_issued_total %d\n", s.rfqEngine.IssuedCount.Load())
	fmt.Fprintf(&b, "# HELP rfq_quotes_executed_total Total firm quotes executed.\n")
	fmt.Fprintf(&b, "# TYPE rfq_quotes_executed_total counter\n")
	fmt.Fprintf(&b, "rfq_quotes_executed_total %d\n", s.rfqEngine.ExecutedCount.Load())
	fmt.Fprintf(&b, "# HELP rfq_quotes_expired_total Total quote execution attempts rejected due to TTL expiry.\n")
	fmt.Fprintf(&b, "# TYPE rfq_quotes_expired_total counter\n")
	fmt.Fprintf(&b, "rfq_quotes_expired_total %d\n", s.rfqEngine.ExpiredCount.Load())
	fmt.Fprintf(&b, "# HELP rfq_quotes_rejected_total Total quote or execution rejections.\n")
	fmt.Fprintf(&b, "# TYPE rfq_quotes_rejected_total counter\n")
	fmt.Fprintf(&b, "rfq_quotes_rejected_total %d\n", s.rfqEngine.RejectedCount.Load())
	for _, pos := range s.inv.Snapshot() {
		fmt.Fprintf(&b, "rfq_inventory_skew_ratio{currency=%q} %.6f\n", pos.Currency, pos.SkewRatio)
		fmt.Fprintf(&b, "rfq_inventory_hard_util_pct{currency=%q} %.4f\n", pos.Currency, pos.HardUtilPct)
	}
	if s.extraMetric != nil {
		b.WriteString(s.extraMetric())
	}
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) handleInventory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"as_of_ms":  s.clock(),
		"positions": s.inv.Snapshot(),
	})
}

func (s *Server) handleBook(w http.ResponseWriter, r *http.Request) {
	pair, err := domain.ParsePair(r.PathValue("base") + "/" + r.PathValue("quote"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	book, ok := s.books.Get(pair)
	if !ok {
		writeErr(w, http.StatusNotFound, "pair book not found")
		return
	}
	now := s.clock()
	depth := book.Depth(now, 10)
	health := book.Health(now)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"pair":   pair.String(),
		"top":    depth.Top,
		"health": health,
		"bids":   depth.Bids,
		"asks":   depth.Asks,
	})
}

type quoteRequestPayload struct {
	ClientID   string            `json:"client_id"`
	ClientTier pricer.ClientTier `json:"client_tier"`
	Pair       string            `json:"pair"`
	Side       domain.Side       `json:"side"`
	BaseQty    float64           `json:"base_qty"`
	TTLMs      int64             `json:"ttl_ms"`
}

func (s *Server) handleRequestQuote(w http.ResponseWriter, r *http.Request) {
	var req quoteRequestPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	pair, err := domain.ParsePair(req.Pair)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	qtyFixed, err := fixed.FromFloat(req.BaseQty)
	if err != nil || qtyFixed <= 0 {
		writeErr(w, http.StatusBadRequest, "base_qty must be a positive number")
		return
	}
	if req.ClientID == "" {
		req.ClientID = "ANON_INST"
	}
	if req.ClientTier == "" {
		req.ClientTier = pricer.TierCorpTreasury
	}

	sq, err := s.rfqEngine.RequestQuote(pricer.PriceRequest{
		ClientID:   req.ClientID,
		ClientTier: req.ClientTier,
		Pair:       pair,
		Side:       req.Side,
		BaseQty:    qtyFixed,
		NowMs:      s.clock(),
	}, req.TTLMs)
	if err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, orderbook.ErrNoActiveLiquidity) {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sq)
}

func (s *Server) handleExecuteQuote(w http.ResponseWriter, r *http.Request) {
	var sq rfq.SignedQuote
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&sq); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid signed quote json")
		return
	}
	receipt, err := s.rfqEngine.ExecuteQuote(sq, s.clock())
	if err != nil {
		switch {
		case errors.Is(err, rfq.ErrInvalidSignature):
			writeErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, rfq.ErrQuoteNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, rfq.ErrQuoteExpired):
			writeErr(w, http.StatusGone, err.Error())
		case errors.Is(err, rfq.ErrQuoteAlreadyExecuted):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			writeErr(w, http.StatusUnprocessableEntity, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
