// Package sor implements a convex marginal-cost Smart Order Router (SOR) that
// optimally splits institutional hedge orders across CEX CLOBs (Coinbase,
// Kraken), XRPL native CLOB, and discretized Ethereum AMMs (Curve StableSwap,
// Uniswap v3) net of proportional taker fees, fixed on-chain gas, and MEV risk.
package sor

import (
	"errors"
	"fmt"
	"sort"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

var (
	// ErrInsufficientLiquidity is returned when combined active venues cannot fill the hedge target.
	ErrInsufficientLiquidity = errors.New("sor: insufficient consolidated liquidity for hedge")
)

// RouterConfig configures MEV/slippage buffers and venue constraints.
type RouterConfig struct {
	// AMMMEVBufferPpm adds a conservative sandwich/MEV protection buffer (in ppm)
	// on public Ethereum AMM legs (default 15 ppm = 0.15 bps).
	AMMMEVBufferPpm int64
	// MaxVenueSharePct caps how much of a single order may route to any one venue
	// if > 0 and < 100 (optional concentration limit; 0 = unconstrained optimal).
	MaxVenueSharePct float64
}

// ChildOrder represents a single venue slice produced by the Smart Order Router.
type ChildOrder struct {
	Venue             domain.VenueID   `json:"venue"`
	VenueType         domain.VenueType `json:"venue_type"`
	Pair              domain.Pair      `json:"pair"`
	Side              domain.Side      `json:"side"`
	BaseQty           int64            `json:"base_qty_fixed"`
	ExpectedVWAP      int64            `json:"expected_vwap_fixed"`      // Net of fee + MEV buffer (ex-gas)
	ExpectedQuote     int64            `json:"expected_quote_fixed"`     // Ex-gas quote notional
	EstimatedGasQuote int64            `json:"estimated_gas_quote_fixed"`
	LimitPrice        int64            `json:"limit_price_fixed"`        // Worst marginal level price
	LevelsSwept       int              `json:"levels_swept"`
}

// RoutePlan summarizes the optimal multi-venue split and quantifies savings vs single-venue routing.
type RoutePlan struct {
	Pair                  domain.Pair  `json:"pair"`
	Side                  domain.Side  `json:"side"`
	TargetBaseQty         int64        `json:"target_base_qty_fixed"`
	PlannedBaseQty        int64        `json:"planned_base_qty_fixed"`
	FullyCovered          bool         `json:"fully_covered"`
	ExpectedAllInVWAP     int64        `json:"expected_all_in_vwap_fixed"`
	TotalQuoteNotional    int64        `json:"total_quote_notional_fixed"`
	TotalGasQuote         int64        `json:"total_gas_quote_fixed"`
	SingleVenueBest       domain.VenueID `json:"single_venue_baseline"`
	SingleVenueAllInVWAP  int64        `json:"single_venue_all_in_vwap_fixed"`
	SavingsQuote          int64        `json:"savings_quote_fixed"` // Positive = SOR saved money vs best single venue
	SavingsPpm            int64        `json:"savings_ppm"`
	Children              []ChildOrder `json:"children"`
}

// Router computes globally optimal multi-venue hedge allocations.
type Router struct {
	books *orderbook.BookManager
	cfg   RouterConfig
}

// NewRouter creates a Smart Order Router backed by BookManager.
func NewRouter(books *orderbook.BookManager, cfg RouterConfig) *Router {
	if cfg.AMMMEVBufferPpm < 0 {
		cfg.AMMMEVBufferPpm = 0
	}
	return &Router{books: books, cfg: cfg}
}

type adjustedLevel struct {
	venue     domain.VenueID
	venueType domain.VenueType
	effPrice  int64 // Fee + MEV adjusted marginal price (1e8)
	qty       int64
}

// Route solves the marginal-cost water-filling optimization across all active venues
// (evaluating subsets of fixed-gas on-chain venues to avoid paying gas for dust legs).
func (r *Router) Route(
	pair domain.Pair,
	side domain.Side,
	baseQty int64,
	nowMs int64,
	excludeVenues map[domain.VenueID]bool,
) (RoutePlan, error) {
	if err := pair.Validate(); err != nil {
		return RoutePlan{}, err
	}
	if err := side.Validate(); err != nil {
		return RoutePlan{}, err
	}
	if baseQty <= 0 {
		return RoutePlan{}, orderbook.ErrInvalidQuantity
	}
	book, ok := r.books.Get(pair)
	if !ok {
		return RoutePlan{}, ErrInsufficientLiquidity
	}

	depth := book.Depth(nowMs, 0)
	rawLevels := depth.Asks
	if side == domain.SideSell {
		rawLevels = depth.Bids
	}
	if len(rawLevels) == 0 {
		return RoutePlan{}, ErrInsufficientLiquidity
	}

	// Build MEV-adjusted level table and extract fixed gas per venue via single-venue sweep probing.
	// Using venue types, AMM venues receive AMMMEVBufferPpm + standard gas heuristics from book sweep.
	gasByVenue := r.extractGasMap(book, pair, side, nowMs)

	levels := make([]adjustedLevel, 0, len(rawLevels))
	venueSet := make(map[domain.VenueID]bool)
	gasVenues := make([]domain.VenueID, 0, 4)

	for _, l := range rawLevels {
		if excludeVenues[l.Venue] {
			continue
		}
		effPx := l.NetPrice
		if isPublicAMM(l.VenueType) && r.cfg.AMMMEVBufferPpm > 0 {
			if side == domain.SideBuy {
				effPx, _ = fixed.MulDivCeil(effPx, fixed.PpmScale+r.cfg.AMMMEVBufferPpm, fixed.PpmScale)
			} else {
				effPx, _ = fixed.MulDiv(effPx, fixed.PpmScale-r.cfg.AMMMEVBufferPpm, fixed.PpmScale)
			}
		}
		levels = append(levels, adjustedLevel{
			venue:     l.Venue,
			venueType: l.VenueType,
			effPrice:  effPx,
			qty:       l.Qty,
		})
		if !venueSet[l.Venue] {
			venueSet[l.Venue] = true
			if gasByVenue[l.Venue] > 0 {
				gasVenues = append(gasVenues, l.Venue)
			}
		}
	}
	if len(levels) == 0 {
		return RoutePlan{}, ErrInsufficientLiquidity
	}

	// Sort levels by marginal all-in efficiency (ascending for BUY, descending for SELL).
	sort.Slice(levels, func(i, j int) bool {
		if levels[i].effPrice != levels[j].effPrice {
			if side == domain.SideBuy {
				return levels[i].effPrice < levels[j].effPrice
			}
			return levels[i].effPrice > levels[j].effPrice
		}
		return levels[i].qty > levels[j].qty
	})

	sort.Slice(gasVenues, func(i, j int) bool { return gasVenues[i] < gasVenues[j] })

	// Exact subset search over gas-bearing venues (typically <= 3 on-chain pools => <= 8 subsets)
	// guarantees the global optimum even with non-convex fixed Ethereum gas costs.
	maxSubsets := 1 << len(gasVenues)
	if len(gasVenues) > 6 {
		maxSubsets = 1 // fallback to greedy water-fill if unusually many gas venues
	}

	var bestPlan RoutePlan
	haveBest := false

	for mask := 0; mask < maxSubsets; mask++ {
		blocked := make(map[domain.VenueID]bool, len(gasVenues))
		for bit, v := range gasVenues {
			if (mask & (1 << bit)) != 0 {
				blocked[v] = true
			}
		}
		plan, ok := waterFill(pair, side, baseQty, levels, gasByVenue, blocked)
		if !ok {
			continue
		}
		if !haveBest || isBetterPlan(side, plan, bestPlan) {
			bestPlan = plan
			haveBest = true
		}
	}

	if !haveBest {
		return RoutePlan{}, ErrInsufficientLiquidity
	}

	// Compute best single-venue baseline for institutional execution-quality attribution.
	r.attachSingleVenueBaseline(&bestPlan, levels, gasByVenue)
	return bestPlan, nil
}

func (r *Router) extractGasMap(book *orderbook.ConsolidatedBook, pair domain.Pair, side domain.Side, nowMs int64) map[domain.VenueID]int64 {
	// Default institutional gas schedule aligned with venue types; exact venue gas is also reflected
	// if book.Sweep touches those venues.
	gas := map[domain.VenueID]int64{
		domain.VenueCoinbase:  0,
		domain.VenueKraken:    0,
		domain.VenueXRPL:      fixed.MustFromFloat(0.0002),
		domain.VenueCurve:     fixed.MustFromFloat(2.50),
		domain.VenueUniswapV3: fixed.MustFromFloat(3.00),
	}
	if sr, err := book.Sweep(side, fixed.MustFromFloat(10_000_000), nowMs); err == nil {
		for _, a := range sr.Allocations {
			gas[a.Venue] = a.GasQuote
		}
	}
	return gas
}

func waterFill(
	pair domain.Pair,
	side domain.Side,
	targetQty int64,
	sortedLevels []adjustedLevel,
	gasByVenue map[domain.VenueID]int64,
	blocked map[domain.VenueID]bool,
) (RoutePlan, bool) {
	rem := targetQty
	var totalFilled, totalQuote int64

	byVenue := make(map[domain.VenueID]*ChildOrder)
	order := make([]domain.VenueID, 0, 5)

	for _, l := range sortedLevels {
		if rem <= 0 {
			break
		}
		if blocked[l.venue] {
			continue
		}
		take := l.qty
		if take > rem {
			take = rem
		}
		notional, err := fixed.Mul(take, l.effPrice)
		if err != nil {
			return RoutePlan{}, false
		}
		totalFilled += take
		totalQuote += notional

		ch, exists := byVenue[l.venue]
		if !exists {
			ch = &ChildOrder{
				Venue:             l.venue,
				VenueType:         l.venueType,
				Pair:              pair,
				Side:              side,
				EstimatedGasQuote: gasByVenue[l.venue],
			}
			byVenue[l.venue] = ch
			order = append(order, l.venue)
		}
		ch.BaseQty += take
		ch.ExpectedQuote += notional
		ch.LimitPrice = l.effPrice
		ch.LevelsSwept++
		rem -= take
	}
	if totalFilled == 0 {
		return RoutePlan{}, false
	}

	var totalGas int64
	children := make([]ChildOrder, 0, len(order))
	for _, v := range order {
		ch := byVenue[v]
		ch.ExpectedVWAP, _ = fixed.Div(ch.ExpectedQuote, ch.BaseQty)
		totalGas += ch.EstimatedGasQuote
		children = append(children, *ch)
	}

	allInQuote := totalQuote + totalGas
	if side == domain.SideSell {
		allInQuote = totalQuote - totalGas
	}
	allInVWAP, err := fixed.Div(allInQuote, totalFilled)
	if err != nil {
		return RoutePlan{}, false
	}

	return RoutePlan{
		Pair:               pair,
		Side:               side,
		TargetBaseQty:      targetQty,
		PlannedBaseQty:     totalFilled,
		FullyCovered:       totalFilled == targetQty,
		ExpectedAllInVWAP:  allInVWAP,
		TotalQuoteNotional: totalQuote,
		TotalGasQuote:      totalGas,
		Children:           children,
	}, true
}

func isBetterPlan(side domain.Side, cand, cur RoutePlan) bool {
	if cand.FullyCovered != cur.FullyCovered {
		return cand.FullyCovered
	}
	if cand.PlannedBaseQty != cur.PlannedBaseQty {
		return cand.PlannedBaseQty > cur.PlannedBaseQty
	}
	if side == domain.SideBuy {
		return cand.ExpectedAllInVWAP < cur.ExpectedAllInVWAP
	}
	return cand.ExpectedAllInVWAP > cur.ExpectedAllInVWAP
}

func (r *Router) attachSingleVenueBaseline(plan *RoutePlan, levels []adjustedLevel, gasByVenue map[domain.VenueID]int64) {
	venues := make(map[domain.VenueID]bool)
	for _, l := range levels {
		venues[l.venue] = true
	}
	var bestSingle RoutePlan
	haveSingle := false

	for v := range venues {
		blocked := make(map[domain.VenueID]bool, len(venues))
		for other := range venues {
			if other != v {
				blocked[other] = true
			}
		}
		sp, ok := waterFill(plan.Pair, plan.Side, plan.TargetBaseQty, levels, gasByVenue, blocked)
		if !ok || !sp.FullyCovered {
			continue
		}
		if !haveSingle || isBetterPlan(plan.Side, sp, bestSingle) {
			bestSingle = sp
			haveSingle = true
		}
	}

	if !haveSingle {
		return
	}
	plan.SingleVenueBest = bestSingle.Children[0].Venue
	plan.SingleVenueAllInVWAP = bestSingle.ExpectedAllInVWAP

	var diffPerUnit int64
	if plan.Side == domain.SideBuy {
		diffPerUnit = bestSingle.ExpectedAllInVWAP - plan.ExpectedAllInVWAP
	} else {
		diffPerUnit = plan.ExpectedAllInVWAP - bestSingle.ExpectedAllInVWAP
	}
	if diffPerUnit > 0 {
		plan.SavingsQuote, _ = fixed.Mul(diffPerUnit, plan.PlannedBaseQty)
		plan.SavingsPpm, _ = fixed.MulDivRound(diffPerUnit, fixed.PpmScale, bestSingle.ExpectedAllInVWAP)
	}
}

func isPublicAMM(t domain.VenueType) bool {
	return t == domain.VenueTypeCurveStableSwap || t == domain.VenueTypeUniswapV3
}

// FormatSummary renders a concise human-readable breakdown of a RoutePlan.
func (p RoutePlan) FormatSummary() string {
	return fmt.Sprintf("%s %s %s | AllInVWAP=%s | Gas=$%s | Saved=$%s (%s vs %s)",
		p.Side, fixed.Format(p.PlannedBaseQty, 0), p.Pair,
		fixed.Format(p.ExpectedAllInVWAP, 6),
		fixed.Format(p.TotalGasQuote, 2),
		fixed.Format(p.SavingsQuote, 2),
		fixed.FormatBps(p.SavingsPpm),
		p.SingleVenueBest,
	)
}
