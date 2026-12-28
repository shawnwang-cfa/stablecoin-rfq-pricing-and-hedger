// Package hedger implements a post-trade institutional Auto-Hedger featuring
// an internalization netting threshold (offsetting opposite client RFQs free
// of external taker fees), Smart Order Router execution dispatch, partial-fill
// waterfall re-routing, and real-time PnL attribution.
package hedger

import (
	"errors"
	"fmt"
	"sync"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/sor"
)

// VenueFillResult reports the execution outcome of a single IOC child hedge order.
type VenueFillResult struct {
	Venue         domain.VenueID
	FilledBaseQty int64
	AvgFillPrice  int64 // Net of taker fee (ex-gas, 1e8)
	QuoteNotional int64
	GasPaidQuote  int64
	Rejected      bool
}

// VenueExecutor dispatches IOC child orders to external CEX / DEX venues.
type VenueExecutor interface {
	ExecuteIOC(child sor.ChildOrder) VenueFillResult
}

// SimulatedExecutor models realistic venue execution with optional partial-fill
// ratios and simulated adverse slippage (in ppm) per venue.
type SimulatedExecutor struct {
	FillRatioByVenue   map[domain.VenueID]float64 // e.g. 0.60 = 60% IOC fill, 40% residual
	SlippagePpmByVenue map[domain.VenueID]int64   // extra realized slippage in ppm
}

// ExecuteIOC simulates an IOC fill on the child order's target venue.
func (s *SimulatedExecutor) ExecuteIOC(child sor.ChildOrder) VenueFillResult {
	ratio := 1.0
	if s != nil && s.FillRatioByVenue != nil {
		if r, ok := s.FillRatioByVenue[child.Venue]; ok {
			ratio = r
		}
	}
	if ratio <= 0 {
		return VenueFillResult{Venue: child.Venue, Rejected: true}
	}
	filledQty := int64(float64(child.BaseQty) * ratio)
	if ratio >= 0.999999 {
		filledQty = child.BaseQty
	}
	slipPpm := int64(0)
	if s != nil && s.SlippagePpmByVenue != nil {
		slipPpm = s.SlippagePpmByVenue[child.Venue]
	}
	fillPx := child.ExpectedVWAP
	if slipPpm != 0 {
		if child.Side == domain.SideBuy {
			fillPx, _ = fixed.MulDivCeil(fillPx, fixed.PpmScale+slipPpm, fixed.PpmScale)
		} else {
			fillPx, _ = fixed.MulDiv(fillPx, fixed.PpmScale-slipPpm, fixed.PpmScale)
		}
	}
	notional, _ := fixed.Mul(filledQty, fillPx)
	return VenueFillResult{
		Venue:         child.Venue,
		FilledBaseQty: filledQty,
		AvgFillPrice:  fillPx,
		QuoteNotional: notional,
		GasPaidQuote:  child.EstimatedGasQuote,
	}
}

// HedgeExecution records a completed post-trade external hedge wave and PnL attribution.
type HedgeExecution struct {
	Pair                   domain.Pair
	DeskSide               domain.Side
	TargetBaseQty          int64
	FilledBaseQty          int64
	ExpectedAllInVWAP      int64
	RealizedAllInVWAP      int64
	TotalGasQuote          int64
	HedgeSlippageQuote     int64 // Realized cost minus expected cost (positive = adverse slippage)
	SORSavingsVsSingle     int64
	SORSavingsPpm          int64
	SingleVenueBaseline    domain.VenueID
	WaterfallRounds        int
	VenueFills             []VenueFillResult
}

// DeskPnLSummary aggregates cumulative RFQ spread capture, internalization volume,
// hedge slippage, and net realized desk PnL.
type DeskPnLSummary struct {
	ClientFillsCount      int
	ExternalHedgesCount   int
	InternalizedBaseQty   int64
	GrossSpreadCapture    int64
	TotalHedgeSlippage    int64
	TotalGasPaid          int64
	TotalSORSavings       int64
	NetRealizedPnLQuote   int64
}

// Config configures internalization threshold and waterfall retry depth.
type Config struct {
	// InternalizeThreshold is the minimum net base exposure (1e8) required before
	// dispatching an external hedge; smaller opposing flows net internally for free.
	InternalizeThreshold int64
	// MaxWaterfallRounds caps residual re-routing attempts after partial IOC fills.
	MaxWaterfallRounds int
}

// AutoHedger listens to RFQ fills, nets small flows internally, routes net exposure
// through sor.Router, handles partial-fill waterfalls, and books hedges to inventory.
type AutoHedger struct {
	router   *sor.Router
	inv      *inventory.Ledger
	executor VenueExecutor
	cfg      Config

	mu             sync.Mutex
	netExposure    map[domain.Pair]int64 // Signed desk base exposure: + = long base, - = short base
	executions     []HedgeExecution
	clientFills    int
	internalized   int64
	grossSpread    int64
	totalSlippage  int64
	totalGas       int64
	totalSORSaved  int64
}

// NewAutoHedger constructs a post-trade auto-hedger.
func NewAutoHedger(router *sor.Router, inv *inventory.Ledger, exec VenueExecutor, cfg Config) *AutoHedger {
	if exec == nil {
		exec = &SimulatedExecutor{}
	}
	if cfg.MaxWaterfallRounds <= 0 {
		cfg.MaxWaterfallRounds = 3
	}
	return &AutoHedger{
		router:      router,
		inv:         inv,
		executor:    exec,
		cfg:         cfg,
		netExposure: make(map[domain.Pair]int64),
	}
}

// OnClientFill handles an executed client RFQ fill, netting against pending internal
// exposure and automatically dispatching a hedge if |netExposure| >= InternalizeThreshold.
func (h *AutoHedger) OnClientFill(rec rfq.FillReceipt) (*HedgeExecution, error) {
	// Desk exposure change: client BUY => desk SOLD base (-BaseQty); client SELL => desk BOUGHT base (+BaseQty).
	delta := -rec.BaseQty
	if rec.Side == domain.SideSell {
		delta = rec.BaseQty
	}

	h.mu.Lock()
	h.clientFills++
	h.grossSpread += rec.SpreadCapture

	prev := h.netExposure[rec.Pair]
	next := prev + delta

	// Calculate how much volume was internalized (offset opposing existing exposure).
	if (prev > 0 && delta < 0) || (prev < 0 && delta > 0) {
		absPrev := abs64(prev)
		absDelta := abs64(delta)
		offset := absPrev
		if absDelta < offset {
			offset = absDelta
		}
		h.internalized += offset
	}
	h.netExposure[rec.Pair] = next
	shouldHedge := abs64(next) >= h.cfg.InternalizeThreshold && h.cfg.InternalizeThreshold >= 0
	if h.cfg.InternalizeThreshold > 0 && abs64(next) < h.cfg.InternalizeThreshold {
		shouldHedge = false
	}
	h.mu.Unlock()

	if !shouldHedge || next == 0 {
		return nil, nil
	}
	return h.FlushHedge(rec.Pair, rec.ExecutedAtMs)
}

// FlushHedge hedges the current net unhedged exposure for pair via SOR + waterfall fallback.
func (h *AutoHedger) FlushHedge(pair domain.Pair, nowMs int64) (*HedgeExecution, error) {
	h.mu.Lock()
	exp := h.netExposure[pair]
	h.mu.Unlock()

	if exp == 0 {
		return nil, nil
	}

	// If desk is short base (exp < 0), desk must BUY base; if long base (exp > 0), desk must SELL base.
	deskSide := domain.SideBuy
	targetQty := -exp
	if exp > 0 {
		deskSide = domain.SideSell
		targetQty = exp
	}

	excluded := make(map[domain.VenueID]bool)
	remQty := targetQty

	var totalFilled, totalQuote, totalGas int64
	var expectedAllInVWAP, sorSavings, sorSavingsPpm int64
	var singleBaseline domain.VenueID
	var fills []VenueFillResult
	rounds := 0

	for remQty > 0 && rounds < h.cfg.MaxWaterfallRounds {
		rounds++
		plan, err := h.router.Route(pair, deskSide, remQty, nowMs, excluded)
		if err != nil {
			if totalFilled > 0 {
				break
			}
			return nil, fmt.Errorf("hedger: route round %d: %w", rounds, err)
		}
		if rounds == 1 {
			expectedAllInVWAP = plan.ExpectedAllInVWAP
			sorSavings = plan.SavingsQuote
			sorSavingsPpm = plan.SavingsPpm
			singleBaseline = plan.SingleVenueBest
		}

		roundFilled := int64(0)
		for _, child := range plan.Children {
			res := h.executor.ExecuteIOC(child)
			fills = append(fills, res)
			if res.Rejected || res.FilledBaseQty < child.BaseQty {
				// Exclude venue that rejected or partially filled before next waterfall round.
				excluded[child.Venue] = true
			}
			if res.FilledBaseQty > 0 {
				roundFilled += res.FilledBaseQty
				totalFilled += res.FilledBaseQty
				totalQuote += res.QuoteNotional
				totalGas += res.GasPaidQuote
				h.inv.RecordHedgeFill(pair, deskSide, res.FilledBaseQty, res.QuoteNotional, res.GasPaidQuote)
			}
		}
		if roundFilled == 0 {
			break
		}
		remQty -= roundFilled
	}

	if totalFilled == 0 {
		return nil, errors.New("hedger: all venue IOC legs rejected")
	}

	realizedAllInQuote := totalQuote + totalGas
	if deskSide == domain.SideSell {
		realizedAllInQuote = totalQuote - totalGas
	}
	realizedAllInVWAP, _ := fixed.Div(realizedAllInQuote, totalFilled)

	// Slippage vs round-1 expected all-in VWAP (positive = adverse slippage cost).
	var slipPerUnit int64
	if deskSide == domain.SideBuy {
		slipPerUnit = realizedAllInVWAP - expectedAllInVWAP
	} else {
		slipPerUnit = expectedAllInVWAP - realizedAllInVWAP
	}
	slippageQuote, _ := fixed.Mul(slipPerUnit, totalFilled)

	execRec := HedgeExecution{
		Pair:                pair,
		DeskSide:            deskSide,
		TargetBaseQty:       targetQty,
		FilledBaseQty:       totalFilled,
		ExpectedAllInVWAP:   expectedAllInVWAP,
		RealizedAllInVWAP:   realizedAllInVWAP,
		TotalGasQuote:       totalGas,
		HedgeSlippageQuote:  slippageQuote,
		SORSavingsVsSingle:  sorSavings,
		SORSavingsPpm:       sorSavingsPpm,
		SingleVenueBaseline: singleBaseline,
		WaterfallRounds:     rounds,
		VenueFills:          fills,
	}

	h.mu.Lock()
	// Reduce net exposure by filled hedge amount.
	if deskSide == domain.SideBuy {
		h.netExposure[pair] += totalFilled
	} else {
		h.netExposure[pair] -= totalFilled
	}
	h.executions = append(h.executions, execRec)
	h.totalSlippage += slippageQuote
	h.totalGas += totalGas
	h.totalSORSaved += sorSavings
	h.mu.Unlock()

	return &execRec, nil
}

// NetExposure returns the current unhedged signed base exposure for pair.
func (h *AutoHedger) NetExposure(pair domain.Pair) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.netExposure[pair]
}

// Summary returns cumulative desk PnL attribution and internalization stats.
func (h *AutoHedger) Summary() DeskPnLSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	return DeskPnLSummary{
		ClientFillsCount:    h.clientFills,
		ExternalHedgesCount: len(h.executions),
		InternalizedBaseQty: h.internalized,
		GrossSpreadCapture:  h.grossSpread,
		TotalHedgeSlippage:  h.totalSlippage,
		TotalGasPaid:        h.totalGas,
		TotalSORSavings:     h.totalSORSaved,
		NetRealizedPnLQuote: h.grossSpread - h.totalSlippage,
	}
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
