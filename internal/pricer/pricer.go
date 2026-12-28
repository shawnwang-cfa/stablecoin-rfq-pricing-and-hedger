// Package pricer implements an Avellaneda-Stoikov inventory-skew OTC RFQ
// pricing engine anchored to the multi-venue Consolidated L2 Order Book,
// with client-tier markups, triangular FX cross-rate synthesis, and a
// pluggable toxic-flow guardrail interface.
package pricer

import (
	"errors"
	"fmt"
	"math"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

var (
	// ErrQuoteHalted is returned when a dynamic guardrail or kill-switch halts quoting.
	ErrQuoteHalted = errors.New("pricer: quoting halted by risk guardrail")

	// ErrClipTooLarge is returned when the requested clip exceeds dynamic or static max clip limits.
	ErrClipTooLarge = errors.New("pricer: requested quantity exceeds max clip limit")

	// ErrInsufficientDepth is returned when consolidated liquidity cannot cover the requested RFQ clip.
	ErrInsufficientDepth = errors.New("pricer: insufficient consolidated depth for requested clip")
)

// ClientTier determines institutional spread markup and default quote TTL.
type ClientTier string

const (
	Tier1Bank         ClientTier = "TIER1_BANK"
	TierMarketMaker   ClientTier = "MARKET_MAKER"
	TierCorpTreasury  ClientTier = "CORP_TREASURY"
)

// TierMarkupPpm returns the base commercial spread markup in ppm (100 ppm = 1.00 bps).
func (t ClientTier) TierMarkupPpm() int64 {
	switch t {
	case Tier1Bank:
		return 50 // 0.50 bps
	case TierMarketMaker:
		return 80 // 0.80 bps
	case TierCorpTreasury:
		return 200 // 2.00 bps
	default:
		return 150 // 1.50 bps
	}
}

// GuardrailDecision is produced by the optional toxic-flow/risk guard (Phase 4 VPIN + Markout).
type GuardrailDecision struct {
	HaltQuoting      bool
	HaltReason       string
	SpreadMultiplier float64 // >= 1.0 multiplier applied to half-spread & markup
	ExtraSpreadPpm   int64   // additive adverse-selection buffer in ppm
	MaxClipOverride  int64   // if > 0, caps max base clip size (1e8)
}

// Guardrail evaluates real-time toxicity and macro stress conditions before issuing a quote.
type Guardrail interface {
	Evaluate(clientID string, pair domain.Pair, side domain.Side, midPrice int64, nowMs int64) GuardrailDecision
}

// ModelParams calibrates the Avellaneda-Stoikov reservation price and optimal spread:
//
//	r(s, q, tau) = s * (1 - q * gamma * sigma^2 * tau)
//	delta_half   = 0.5 * (gamma * sigma^2 * tau + (2/gamma) * ln(1 + gamma/kappa))
type ModelParams struct {
	Gamma          float64 // Inventory risk-aversion parameter (e.g. 0.15)
	SigmaStable    float64 // Volatility for 1:1 USD stablecoin pairs (e.g. 0.0025)
	SigmaFX        float64 // Volatility for FX cross pairs like EURC/USDC, USDC/CAD (e.g. 0.0120)
	Kappa          float64 // Order-arrival intensity decay parameter (e.g. 15000.0)
	HorizonTau     float64 // Inventory holding horizon fraction (e.g. 1.0)
	MaxSkewPpm     int64   // Max reservation price skew clamp in ppm (e.g. 1500 = 15 bps)
	MinHalfSpread  int64   // Floor half-spread in ppm (e.g. 30 = 0.30 bps)
	DefaultMaxClip int64   // Max single-ticket base notional in 1e8 (default 10,000,000)
}

// DefaultModelParams returns calibrated institutional OTC FX / stablecoin defaults.
func DefaultModelParams() ModelParams {
	return ModelParams{
		Gamma:          0.20,
		SigmaStable:    0.0030, // 30 bps horizon vol for stablecoins
		SigmaFX:        0.0120, // 120 bps horizon vol for EUR/CAD crosses
		Kappa:          25000.0,
		HorizonTau:     1.0,
		MaxSkewPpm:     2000, // cap skew at ±20 bps
		MinHalfSpread:  30,   // 0.30 bps floor
		DefaultMaxClip: fixed.MustFromFloat(10_000_000),
	}
}

// PriceRequest defines an incoming OTC RFQ pricing inquiry.
type PriceRequest struct {
	ClientID   string
	ClientTier ClientTier
	Pair       domain.Pair
	Side       domain.Side // Client perspective: BUY = client buys Base; SELL = client sells Base
	BaseQty    int64       // Requested Base quantity (1e8)
	NowMs      int64
}

// PriceQuote contains the computed firm quote price plus full institutional attribution.
type PriceQuote struct {
	Pair             domain.Pair
	Side             domain.Side
	BaseQty          int64
	ReferenceMid     int64 // Consolidated top-of-book mid (1e8)
	SweepAllInVWAP   int64 // Underlying hedge sweep cost (1e8)
	ReservationMid   int64 // Avellaneda-Stoikov skewed reservation mid (1e8)
	QuotePrice       int64 // Final executable quote price offered to client (1e8)
	InventorySkewPpm int64 // Signed reservation shift in ppm (negative = lowered to offload long)
	HalfSpreadPpm    int64 // Avellaneda-Stoikov + toxicity half-spread in ppm
	TierMarkupPpm    int64 // Client tier commercial markup in ppm
	ImpactPpm        int64 // Underlying sweep market impact in ppm
	SyntheticCross   bool  // True if priced via triangular leg synthesis
	GuardrailApplied bool
}

// Pricer computes executable OTC RFQ prices using the ConsolidatedBook and Inventory Ledger.
type Pricer struct {
	books     *orderbook.BookManager
	inventory *inventory.Ledger
	params    ModelParams
	guardrail Guardrail
}

// NewPricer constructs an Avellaneda-Stoikov OTC RFQ Pricer.
func NewPricer(books *orderbook.BookManager, inv *inventory.Ledger, params ModelParams, guard Guardrail) *Pricer {
	if params.Gamma <= 0 {
		params = DefaultModelParams()
	}
	if params.DefaultMaxClip <= 0 {
		params.DefaultMaxClip = fixed.MustFromFloat(10_000_000)
	}
	return &Pricer{
		books:     books,
		inventory: inv,
		params:    params,
		guardrail: guard,
	}
}

// SetGuardrail attaches or replaces the dynamic toxic-flow guardrail at runtime.
func (p *Pricer) SetGuardrail(g Guardrail) {
	p.guardrail = g
}

// Price evaluates a client RFQ inquiry and returns an executable firm price with full attribution.
func (p *Pricer) Price(req PriceRequest) (PriceQuote, error) {
	if err := req.Pair.Validate(); err != nil {
		return PriceQuote{}, err
	}
	if err := req.Side.Validate(); err != nil {
		return PriceQuote{}, err
	}
	if req.BaseQty <= 0 {
		return PriceQuote{}, orderbook.ErrInvalidQuantity
	}

	maxClip := p.params.DefaultMaxClip

	// 1. Resolve underlying consolidated hedge cost (direct or triangular synthetic).
	midPx, sweepAllIn, impactPpm, synthetic, err := p.resolveUnderlying(req.Pair, req.Side, req.BaseQty, req.NowMs)
	if err != nil {
		return PriceQuote{}, err
	}

	// 2. Evaluate optional toxic-flow / depeg guardrails (Phase 4).
	var guardDec GuardrailDecision
	guardDec.SpreadMultiplier = 1.0
	guardApplied := false
	if p.guardrail != nil {
		guardDec = p.guardrail.Evaluate(req.ClientID, req.Pair, req.Side, midPx, req.NowMs)
		if guardDec.HaltQuoting {
			return PriceQuote{}, fmt.Errorf("%w: %s", ErrQuoteHalted, guardDec.HaltReason)
		}
		if guardDec.SpreadMultiplier < 1.0 {
			guardDec.SpreadMultiplier = 1.0
		}
		if guardDec.MaxClipOverride > 0 && guardDec.MaxClipOverride < maxClip {
			maxClip = guardDec.MaxClipOverride
		}
		if guardDec.SpreadMultiplier > 1.0 || guardDec.ExtraSpreadPpm > 0 || guardDec.MaxClipOverride > 0 {
			guardApplied = true
		}
	}
	if req.BaseQty > maxClip {
		return PriceQuote{}, fmt.Errorf("%w: requested %s > max %s",
			ErrClipTooLarge, fixed.Format(req.BaseQty, 2), fixed.Format(maxClip, 2))
	}

	// 3. Avellaneda-Stoikov reservation skew and optimal half-spread.
	sigma := p.sigmaForPair(req.Pair)
	qBase := p.inventory.SkewRatio(req.Pair.Base)
	qQuote := p.inventory.SkewRatio(req.Pair.Quote)
	// Relative pair inventory imbalance: long Base or short Quote -> positive qNet -> lower reservation price.
	qNet := qBase - 0.5*qQuote

	// Fractional reservation shift: -qNet * gamma * sigma^2 * tau (amplified to institutional bps scale).
	// Scale factor 1e6 converts fractional shift into ppm.
	varTerm := p.params.Gamma * sigma * sigma * p.params.HorizonTau
	skewFrac := -qNet * varTerm * 100.0 // calibrated so q=1.0 on FX yields ~2-5 bps skew
	skewPpm := int64(math.Round(skewFrac * float64(fixed.PpmScale)))
	if skewPpm > p.params.MaxSkewPpm {
		skewPpm = p.params.MaxSkewPpm
	}
	if skewPpm < -p.params.MaxSkewPpm {
		skewPpm = -p.params.MaxSkewPpm
	}

	// Optimal AS half-spread: 0.5 * (gamma*sigma^2*tau + (2/gamma)*ln(1 + gamma/kappa))
	asHalfFrac := 0.5 * (varTerm + (2.0/p.params.Gamma)*math.Log(1.0+p.params.Gamma/p.params.Kappa))
	halfSpreadPpm := int64(math.Round(asHalfFrac * float64(fixed.PpmScale)))
	if halfSpreadPpm < p.params.MinHalfSpread {
		halfSpreadPpm = p.params.MinHalfSpread
	}
	halfSpreadPpm = int64(math.Round(float64(halfSpreadPpm)*guardDec.SpreadMultiplier)) + guardDec.ExtraSpreadPpm

	tierMarkup := int64(math.Round(float64(req.ClientTier.TierMarkupPpm()) * guardDec.SpreadMultiplier))

	// Compute reservation mid: midPx * (1 + skewPpm / 1e6).
	resMid, err := fixed.MulDivRound(midPx, fixed.PpmScale+skewPpm, fixed.PpmScale)
	if err != nil {
		return PriceQuote{}, err
	}

	// Anchor quote to the sweep hedge cost shifted by inventory skew + half-spread + tier markup.
	// Client BUY (desk sells Base): desk charges sweepAllIn + skew + halfSpread + markup.
	// Client SELL (desk buys Base): desk pays sweepAllIn + skew - halfSpread - markup.
	var totalAdjPpm int64
	if req.Side == domain.SideBuy {
		totalAdjPpm = skewPpm + halfSpreadPpm + tierMarkup
	} else {
		totalAdjPpm = skewPpm - halfSpreadPpm - tierMarkup
	}

	var quotePx int64
	if req.Side == domain.SideBuy {
		quotePx, err = fixed.MulDivCeil(sweepAllIn, fixed.PpmScale+totalAdjPpm, fixed.PpmScale)
	} else {
		quotePx, err = fixed.MulDiv(sweepAllIn, fixed.PpmScale+totalAdjPpm, fixed.PpmScale)
	}
	if err != nil {
		return PriceQuote{}, err
	}

	// 4. Verify hard inventory limits before issuing firm quote.
	if err := p.inventory.CheckCapacity(req.Pair, req.Side, req.BaseQty, quotePx); err != nil {
		return PriceQuote{}, err
	}

	return PriceQuote{
		Pair:             req.Pair,
		Side:             req.Side,
		BaseQty:          req.BaseQty,
		ReferenceMid:     midPx,
		SweepAllInVWAP:   sweepAllIn,
		ReservationMid:   resMid,
		QuotePrice:       quotePx,
		InventorySkewPpm: skewPpm,
		HalfSpreadPpm:    halfSpreadPpm,
		TierMarkupPpm:    tierMarkup,
		ImpactPpm:        impactPpm,
		SyntheticCross:   synthetic,
		GuardrailApplied: guardApplied,
	}, nil
}

func (p *Pricer) resolveUnderlying(
	pair domain.Pair,
	side domain.Side,
	baseQty int64,
	nowMs int64,
) (midPx, sweepAllIn, impactPpm int64, synthetic bool, err error) {
	if book, ok := p.books.Get(pair); ok {
		res, serr := book.Sweep(side, baseQty, nowMs)
		if serr != nil {
			return 0, 0, 0, false, serr
		}
		if !res.FullyFilled {
			return 0, 0, 0, false, fmt.Errorf("%w: %s filled %s of %s",
				ErrInsufficientDepth, pair, fixed.Format(res.FilledQty, 2), fixed.Format(baseQty, 2))
		}
		return res.MidPrice, res.AllInVWAP, res.ImpactPpm, false, nil
	}

	// Triangular cross-rate synthesis via USDC or USD bridge (e.g. EURC/CAD = EURC/USDC * USDC/CAD).
	bridges := []domain.Currency{domain.USDC, domain.USD}
	for _, bridge := range bridges {
		if bridge == pair.Base || bridge == pair.Quote {
			continue
		}
		leg1Pair := domain.Pair{Base: pair.Base, Quote: bridge}
		leg2Pair := domain.Pair{Base: bridge, Quote: pair.Quote}
		b1, ok1 := p.books.Get(leg1Pair)
		b2, ok2 := p.books.Get(leg2Pair)
		if !ok1 || !ok2 {
			continue
		}
		r1, e1 := b1.Sweep(side, baseQty, nowMs)
		if e1 != nil || !r1.FullyFilled {
			continue
		}
		bridgeQty, err := fixed.Mul(baseQty, r1.AllInVWAP)
		if err != nil {
			continue
		}
		r2, e2 := b2.Sweep(side, bridgeQty, nowMs)
		if e2 != nil || !r2.FullyFilled {
			continue
		}
		synMid, err := fixed.Mul(r1.MidPrice, r2.MidPrice)
		if err != nil {
			return 0, 0, 0, false, err
		}
		synAllIn, err := fixed.Mul(r1.AllInVWAP, r2.AllInVWAP)
		if err != nil {
			return 0, 0, 0, false, err
		}
		var diff int64
		if side == domain.SideBuy {
			diff = synAllIn - synMid
		} else {
			diff = synMid - synAllIn
		}
		imp, _ := fixed.MulDivRound(diff, fixed.PpmScale, synMid)
		return synMid, synAllIn, imp, true, nil
	}

	return 0, 0, 0, false, fmt.Errorf("%w: no direct or triangular book for %s", orderbook.ErrNoActiveLiquidity, pair)
}

func (p *Pricer) sigmaForPair(pair domain.Pair) float64 {
	isUSDStable := func(c domain.Currency) bool {
		return c == domain.USD || c == domain.USDC || c == domain.RLUSD
	}
	if isUSDStable(pair.Base) && isUSDStable(pair.Quote) {
		return p.params.SigmaStable
	}
	return p.params.SigmaFX
}
