// Package rfq implements an institutional Signed Firm Quote (RFQ) state machine
// issuing Ed25519 cryptographically signed quotes with millisecond TTLs,
// replay/idempotency protection, atomic inventory booking, and post-fill hooks.
package rfq

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
)

var (
	// ErrInvalidSignature is returned when a submitted quote fails Ed25519 verification.
	ErrInvalidSignature = errors.New("rfq: invalid ed25519 quote signature")

	// ErrQuoteNotFound is returned when executing an unknown quote_id.
	ErrQuoteNotFound = errors.New("rfq: quote not found")

	// ErrQuoteExpired is returned when executing a quote after its millisecond TTL.
	ErrQuoteExpired = errors.New("rfq: quote expired")

	// ErrQuoteAlreadyExecuted is returned on duplicate/replayed execution attempts.
	ErrQuoteAlreadyExecuted = errors.New("rfq: quote already executed")
)

// SignedQuote is a tamper-proof, cryptographically signed firm OTC quote.
type SignedQuote struct {
	QuoteID          string            `json:"quote_id"`
	ClientID         string            `json:"client_id"`
	ClientTier       pricer.ClientTier `json:"client_tier"`
	Pair             string            `json:"pair"`
	Side             domain.Side       `json:"side"`
	BaseQty          int64             `json:"base_qty_fixed"`
	BaseQtyHuman     string            `json:"base_qty"`
	QuotePrice       int64             `json:"quote_price_fixed"`
	QuotePriceHuman  string            `json:"quote_price"`
	QuoteNotional    int64             `json:"quote_notional_fixed"`
	ReferenceMid     int64             `json:"reference_mid_fixed"`
	SweepAllInVWAP   int64             `json:"sweep_all_in_vwap_fixed"`
	InventorySkewPpm int64             `json:"inventory_skew_ppm"`
	HalfSpreadPpm    int64             `json:"half_spread_ppm"`
	TierMarkupPpm    int64             `json:"tier_markup_ppm"`
	SyntheticCross   bool              `json:"synthetic_cross"`
	IssuedAtMs       int64             `json:"issued_at_ms"`
	ExpiresAtMs      int64             `json:"expires_at_ms"`
	Nonce            string            `json:"nonce"`
	SignatureHex     string            `json:"signature_hex"`
	SignerPubKeyHex  string            `json:"signer_pubkey_hex"`
}

// CanonicalPayload returns the exact deterministic bytes covered by Ed25519 signing.
func (q SignedQuote) CanonicalPayload() []byte {
	s := fmt.Sprintf("RFQ-V1|%s|%s|%s|%s|%d|%d|%d|%d|%s",
		q.QuoteID, q.ClientID, q.Pair, q.Side,
		q.BaseQty, q.QuotePrice, q.IssuedAtMs, q.ExpiresAtMs, q.Nonce,
	)
	return []byte(s)
}

// FillReceipt records an executed firm RFQ fill and downstream attribution metadata.
type FillReceipt struct {
	FillID          string      `json:"fill_id"`
	QuoteID         string      `json:"quote_id"`
	ClientID        string      `json:"client_id"`
	Pair            domain.Pair `json:"pair"`
	Side            domain.Side `json:"side"`
	BaseQty         int64       `json:"base_qty_fixed"`
	ExecPrice       int64       `json:"exec_price_fixed"`
	QuoteNotional   int64       `json:"quote_notional_fixed"`
	ReferenceMid    int64       `json:"reference_mid_fixed"`
	SweepAllInVWAP  int64       `json:"sweep_all_in_vwap_fixed"`
	ExecutedAtMs    int64       `json:"executed_at_ms"`
	SpreadCapture   int64       `json:"spread_capture_quote_fixed"` // Expected desk gross edge vs sweep VWAP
}

// EngineConfig configures TTL, clock injection, and optional deterministic signing key.
type EngineConfig struct {
	DefaultTTLMs int64
	Clock        func() int64
	PrivateKey   ed25519.PrivateKey // Auto-generated if nil
	OnFill       func(FillReceipt)  // Post-trade hook for Markout tracking & Auto-Hedger
}

type storedQuote struct {
	quote    SignedQuote
	executed bool
}

// Engine issues and executes Ed25519 Signed Firm Quotes.
type Engine struct {
	pricer  *pricer.Pricer
	inv     *inventory.Ledger
	privKey ed25519.PrivateKey
	pubKey  ed25519.PublicKey
	pubHex  string
	ttlMs   int64
	clock   func() int64

	mu       sync.Mutex
	quotes   map[string]*storedQuote
	onFill   []func(FillReceipt)
	quoteSeq atomic.Uint64
	fillSeq  atomic.Uint64

	// Telemetry counters
	IssuedCount   atomic.Int64
	ExecutedCount atomic.Int64
	ExpiredCount  atomic.Int64
	RejectedCount atomic.Int64
}

// NewEngine creates an RFQ engine backed by the given Pricer and Inventory Ledger.
func NewEngine(p *pricer.Pricer, inv *inventory.Ledger, cfg EngineConfig) (*Engine, error) {
	priv := cfg.PrivateKey
	var pub ed25519.PublicKey
	if len(priv) == 0 {
		var err error
		pub, priv, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("rfq: generate ed25519 key: %w", err)
		}
	} else {
		pub = priv.Public().(ed25519.PublicKey)
	}
	ttl := cfg.DefaultTTLMs
	if ttl <= 0 {
		ttl = 2000 // 2,000ms institutional firm quote TTL
	}
	clk := cfg.Clock
	if clk == nil {
		clk = func() int64 { return time.Now().UnixMilli() }
	}
	e := &Engine{
		pricer:  p,
		inv:     inv,
		privKey: priv,
		pubKey:  pub,
		pubHex:  hex.EncodeToString(pub),
		ttlMs:   ttl,
		clock:   clk,
		quotes:  make(map[string]*storedQuote),
	}
	if cfg.OnFill != nil {
		e.onFill = append(e.onFill, cfg.OnFill)
	}
	return e, nil
}

// RegisterFillHook registers an additional post-trade listener (e.g., Markout tracker or Auto-Hedger).
func (e *Engine) RegisterFillHook(fn func(FillReceipt)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onFill = append(e.onFill, fn)
}

// PublicKeyHex returns the hex-encoded Ed25519 public key used to verify firm quotes.
func (e *Engine) PublicKeyHex() string {
	return e.pubHex
}

// RequestQuote prices an RFQ and returns an Ed25519-signed executable quote valid for TTLMs.
func (e *Engine) RequestQuote(req pricer.PriceRequest, ttlMs int64) (SignedQuote, error) {
	now := req.NowMs
	if now <= 0 {
		now = e.clock()
		req.NowMs = now
	}
	if ttlMs <= 0 {
		ttlMs = e.ttlMs
	}

	pq, err := e.pricer.Price(req)
	if err != nil {
		e.RejectedCount.Add(1)
		return SignedQuote{}, err
	}

	notional, err := fixed.Mul(pq.BaseQty, pq.QuotePrice)
	if err != nil {
		return SignedQuote{}, err
	}

	var nonceBytes [8]byte
	_, _ = rand.Read(nonceBytes[:])
	seq := e.quoteSeq.Add(1)

	sq := SignedQuote{
		QuoteID:          fmt.Sprintf("RFQ-%d-%06d", now, seq),
		ClientID:         req.ClientID,
		ClientTier:       req.ClientTier,
		Pair:             req.Pair.String(),
		Side:             req.Side,
		BaseQty:          pq.BaseQty,
		BaseQtyHuman:     fixed.Format(pq.BaseQty, 2),
		QuotePrice:       pq.QuotePrice,
		QuotePriceHuman:  fixed.Format(pq.QuotePrice, 6),
		QuoteNotional:    notional,
		ReferenceMid:     pq.ReferenceMid,
		SweepAllInVWAP:   pq.SweepAllInVWAP,
		InventorySkewPpm: pq.InventorySkewPpm,
		HalfSpreadPpm:    pq.HalfSpreadPpm,
		TierMarkupPpm:    pq.TierMarkupPpm,
		SyntheticCross:   pq.SyntheticCross,
		IssuedAtMs:       now,
		ExpiresAtMs:      now + ttlMs,
		Nonce:            hex.EncodeToString(nonceBytes[:]),
		SignerPubKeyHex:  e.pubHex,
	}
	sig := ed25519.Sign(e.privKey, sq.CanonicalPayload())
	sq.SignatureHex = hex.EncodeToString(sig)

	e.mu.Lock()
	e.quotes[sq.QuoteID] = &storedQuote{quote: sq}
	e.mu.Unlock()
	e.IssuedCount.Add(1)

	return sq, nil
}

// VerifySignature verifies the Ed25519 signature of a SignedQuote against this engine's public key.
func (e *Engine) VerifySignature(sq SignedQuote) bool {
	sig, err := hex.DecodeString(sq.SignatureHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(e.pubKey, sq.CanonicalPayload(), sig)
}

// ExecuteQuote atomically validates the Ed25519 signature, TTL expiry, and single-use
// idempotency, books the fill into the Inventory Ledger, and notifies post-fill hooks.
func (e *Engine) ExecuteQuote(sq SignedQuote, nowMs int64) (FillReceipt, error) {
	if nowMs <= 0 {
		nowMs = e.clock()
	}
	if !e.VerifySignature(sq) {
		e.RejectedCount.Add(1)
		return FillReceipt{}, ErrInvalidSignature
	}

	pair, err := domain.ParsePair(sq.Pair)
	if err != nil {
		return FillReceipt{}, err
	}

	e.mu.Lock()
	rec, ok := e.quotes[sq.QuoteID]
	if !ok {
		e.mu.Unlock()
		e.RejectedCount.Add(1)
		return FillReceipt{}, ErrQuoteNotFound
	}
	if rec.executed {
		e.mu.Unlock()
		e.RejectedCount.Add(1)
		return FillReceipt{}, ErrQuoteAlreadyExecuted
	}
	if nowMs > rec.quote.ExpiresAtMs {
		e.mu.Unlock()
		e.ExpiredCount.Add(1)
		return FillReceipt{}, fmt.Errorf("%w: expired %dms ago", ErrQuoteExpired, nowMs-rec.quote.ExpiresAtMs)
	}
	// Ensure exact canonical match with stored quote.
	if string(rec.quote.CanonicalPayload()) != string(sq.CanonicalPayload()) {
		e.mu.Unlock()
		e.RejectedCount.Add(1)
		return FillReceipt{}, ErrInvalidSignature
	}

	// Atomically book inventory before marking executed so hard-limit errors do not burn quote state.
	if err := e.inv.RecordClientFill(pair, sq.Side, sq.BaseQty, sq.QuotePrice); err != nil {
		e.mu.Unlock()
		e.RejectedCount.Add(1)
		return FillReceipt{}, err
	}
	rec.executed = true
	hooks := make([]func(FillReceipt), len(e.onFill))
	copy(hooks, e.onFill)
	e.mu.Unlock()

	// Gross spread capture vs underlying hedge sweep cost.
	var edgePerUnit int64
	if sq.Side == domain.SideBuy {
		edgePerUnit = sq.QuotePrice - sq.SweepAllInVWAP
	} else {
		edgePerUnit = sq.SweepAllInVWAP - sq.QuotePrice
	}
	spreadCapture, _ := fixed.Mul(edgePerUnit, sq.BaseQty)

	receipt := FillReceipt{
		FillID:         fmt.Sprintf("FILL-%d-%06d", nowMs, e.fillSeq.Add(1)),
		QuoteID:        sq.QuoteID,
		ClientID:       sq.ClientID,
		Pair:           pair,
		Side:           sq.Side,
		BaseQty:        sq.BaseQty,
		ExecPrice:      sq.QuotePrice,
		QuoteNotional:  sq.QuoteNotional,
		ReferenceMid:   sq.ReferenceMid,
		SweepAllInVWAP: sq.SweepAllInVWAP,
		ExecutedAtMs:   nowMs,
		SpreadCapture:  spreadCapture,
	}
	e.ExecutedCount.Add(1)

	for _, fn := range hooks {
		fn(receipt)
	}
	return receipt, nil
}
