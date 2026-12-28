// Package orderbook implements a thread-safe multi-venue Consolidated L2 Order
// Book merging CEX CLOBs (Coinbase, Kraken), DEX CLOBs (XRPL), and discretized
// on-chain AMM liquidity curves (Curve StableSwap, Uniswap v3) with fee-adjusted
// price priority, staleness circuit-breaking, and gas-aware VWAP sweeping.
package orderbook

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

var (
	// ErrPairMismatch is returned when updating a book with a snapshot for another pair.
	ErrPairMismatch = errors.New("orderbook: snapshot pair mismatch")

	// ErrStaleSequence is returned when an out-of-order venue sequence number arrives.
	ErrStaleSequence = errors.New("orderbook: out-of-order venue sequence")

	// ErrNoActiveLiquidity is returned when all venues are empty or stale.
	ErrNoActiveLiquidity = errors.New("orderbook: no active liquidity available")

	// ErrInvalidQuantity is returned when sweeping a non-positive base quantity.
	ErrInvalidQuantity = errors.New("orderbook: sweep quantity must be positive")
)

// Config controls staleness protection and clock injection for a ConsolidatedBook.
type Config struct {
	// MaxStalenessMs is the maximum age (in milliseconds) before a venue snapshot
	// is evicted from quoting and sweeping. Defaults to 1500ms if <= 0.
	MaxStalenessMs int64
	// Clock returns current Unix epoch milliseconds. Defaults to time.Now().UnixMilli().
	Clock func() int64
}

// VenueHealth reports freshness and depth status of a single venue feed.
type VenueHealth struct {
	Venue       domain.VenueID
	VenueType   domain.VenueType
	Sequence    uint64
	TimestampMs int64
	AgeMs       int64
	Stale       bool
	BidLevels   int
	AskLevels   int
	TotalBidQty int64
	TotalAskQty int64
}

// BookHealth summarizes venue availability across the consolidated book.
type BookHealth struct {
	Pair         domain.Pair
	AsOfMs       int64
	ActiveVenues []domain.VenueID
	StaleVenues  []domain.VenueID
	Venues       []VenueHealth
	Healthy      bool
}

// TopOfBook captures the best fee-adjusted consolidated bid/ask and spread metrics.
type TopOfBook struct {
	Pair         domain.Pair
	AsOfMs       int64
	BestBid      int64 // Fee-adjusted net bid (1e8)
	BestBidQty   int64
	BestBidVenue domain.VenueID
	BestAsk      int64 // Fee-adjusted net ask (1e8)
	BestAskQty   int64
	BestAskVenue domain.VenueID
	MidPrice     int64 // Midpoint of net BestBid and BestAsk (1e8)
	SpreadPpm    int64 // (BestAsk - BestBid) / Mid in ppm (100 ppm = 1 bps)
	Crossed      bool  // True when BestBid >= BestAsk across venues (arb opportunity)
	ActiveVenues int
	StaleVenues  int
}

// ConsolidatedDepth is a point-in-time snapshot of the merged multi-venue L2 book.
type ConsolidatedDepth struct {
	Top  TopOfBook
	Bids []domain.PriceLevel
	Asks []domain.PriceLevel
}

// VenueAllocation records the fill breakdown attributed to a single venue during a sweep.
type VenueAllocation struct {
	Venue         domain.VenueID
	VenueType     domain.VenueType
	FilledQty     int64 // Base quantity filled on this venue (1e8)
	QuoteNotional int64 // Net-of-fee quote notional (ex-gas, 1e8)
	VWAP          int64 // Venue net-of-fee VWAP (ex-gas, 1e8)
	GasQuote      int64 // Fixed gas cost incurred if venue is touched (1e8)
	LevelsUsed    int
}

// SweepResult describes the exact execution cost of sweeping a given base clip size
// through the consolidated fee-adjusted order book.
type SweepResult struct {
	Pair               domain.Pair
	Side               domain.Side
	AsOfMs             int64
	RequestedQty       int64
	FilledQty          int64
	FullyFilled        bool
	MidPrice           int64 // Consolidated top-of-book mid at sweep time (1e8)
	VWAP               int64 // Fee-adjusted VWAP excluding fixed gas (1e8)
	AllInVWAP          int64 // Fee-adjusted VWAP including amortized fixed gas (1e8)
	TotalQuoteNotional int64 // Ex-gas quote notional (1e8)
	TotalGasQuote      int64 // Sum of fixed gas across touched venues (1e8)
	ImpactPpm          int64 // Signed slippage vs MidPrice in ppm (positive = cost)
	Allocations        []VenueAllocation
}

type storedVenue struct {
	snap domain.VenueBookSnapshot
}

// ConsolidatedBook aggregates real-time L2 snapshots across multiple CEX and on-chain venues.
type ConsolidatedBook struct {
	mu             sync.RWMutex
	pair           domain.Pair
	maxStalenessMs int64
	clock          func() int64
	venues         map[domain.VenueID]storedVenue
}

// NewConsolidatedBook initializes a thread-safe ConsolidatedBook for a currency pair.
func NewConsolidatedBook(pair domain.Pair, cfg Config) (*ConsolidatedBook, error) {
	if err := pair.Validate(); err != nil {
		return nil, err
	}
	maxStale := cfg.MaxStalenessMs
	if maxStale <= 0 {
		maxStale = 1500
	}
	clk := cfg.Clock
	if clk == nil {
		clk = func() int64 { return time.Now().UnixMilli() }
	}
	return &ConsolidatedBook{
		pair:           pair,
		maxStalenessMs: maxStale,
		clock:          clk,
		venues:         make(map[domain.VenueID]storedVenue),
	}, nil
}

// Pair returns the currency pair managed by this book.
func (b *ConsolidatedBook) Pair() domain.Pair {
	return b.pair
}

// UpdateSnapshot ingests a venue snapshot, validates monotonicity, pre-computes
// fee-adjusted NetPrice for every level, and atomically replaces that venue's book.
func (b *ConsolidatedBook) UpdateSnapshot(snap domain.VenueBookSnapshot) error {
	if err := snap.Validate(); err != nil {
		return err
	}
	if snap.Pair != b.pair {
		return fmt.Errorf("%w: book=%s got=%s", ErrPairMismatch, b.pair, snap.Pair)
	}

	// Normalize levels outside the write lock to minimize critical section latency.
	bids := make([]domain.PriceLevel, len(snap.Bids))
	for i, lvl := range snap.Bids {
		netPx, err := fixed.ApplyBidFee(lvl.Price, snap.FeeSchedule.TakerFeePpm)
		if err != nil {
			return fmt.Errorf("orderbook: bid fee calc on %s: %w", snap.Venue, err)
		}
		lvl.NetPrice = netPx
		lvl.Venue = snap.Venue
		lvl.VenueType = snap.VenueType
		bids[i] = lvl
	}
	sort.Slice(bids, func(i, j int) bool {
		if bids[i].NetPrice != bids[j].NetPrice {
			return bids[i].NetPrice > bids[j].NetPrice
		}
		return bids[i].Qty > bids[j].Qty
	})

	asks := make([]domain.PriceLevel, len(snap.Asks))
	for i, lvl := range snap.Asks {
		netPx, err := fixed.ApplyAskFee(lvl.Price, snap.FeeSchedule.TakerFeePpm)
		if err != nil {
			return fmt.Errorf("orderbook: ask fee calc on %s: %w", snap.Venue, err)
		}
		lvl.NetPrice = netPx
		lvl.Venue = snap.Venue
		lvl.VenueType = snap.VenueType
		asks[i] = lvl
	}
	sort.Slice(asks, func(i, j int) bool {
		if asks[i].NetPrice != asks[j].NetPrice {
			return asks[i].NetPrice < asks[j].NetPrice
		}
		return asks[i].Qty > asks[j].Qty
	})

	normalized := snap
	normalized.Bids = bids
	normalized.Asks = asks

	b.mu.Lock()
	defer b.mu.Unlock()

	if prev, ok := b.venues[snap.Venue]; ok {
		if snap.Sequence > 0 && prev.snap.Sequence > 0 && snap.Sequence < prev.snap.Sequence {
			return fmt.Errorf("%w: venue=%s prev=%d got=%d", ErrStaleSequence, snap.Venue, prev.snap.Sequence, snap.Sequence)
		}
	}
	b.venues[snap.Venue] = storedVenue{snap: normalized}
	return nil
}

func (b *ConsolidatedBook) resolveNow(nowMs int64) int64 {
	if nowMs > 0 {
		return nowMs
	}
	return b.clock()
}

func (b *ConsolidatedBook) isStale(tsMs, nowMs int64) bool {
	return nowMs-tsMs > b.maxStalenessMs
}

// Health evaluates venue freshness and depth against the staleness circuit breaker.
func (b *ConsolidatedBook) Health(nowMs int64) BookHealth {
	now := b.resolveNow(nowMs)

	b.mu.RLock()
	defer b.mu.RUnlock()

	out := BookHealth{
		Pair:   b.pair,
		AsOfMs: now,
		Venues: make([]VenueHealth, 0, len(b.venues)),
	}
	for _, sv := range b.venues {
		s := sv.snap
		age := now - s.TimestampMs
		stale := age > b.maxStalenessMs
		var bidQty, askQty int64
		for _, l := range s.Bids {
			bidQty += l.Qty
		}
		for _, l := range s.Asks {
			askQty += l.Qty
		}
		out.Venues = append(out.Venues, VenueHealth{
			Venue:       s.Venue,
			VenueType:   s.VenueType,
			Sequence:    s.Sequence,
			TimestampMs: s.TimestampMs,
			AgeMs:       age,
			Stale:       stale,
			BidLevels:   len(s.Bids),
			AskLevels:   len(s.Asks),
			TotalBidQty: bidQty,
			TotalAskQty: askQty,
		})
		if stale {
			out.StaleVenues = append(out.StaleVenues, s.Venue)
		} else {
			out.ActiveVenues = append(out.ActiveVenues, s.Venue)
		}
	}
	sort.Slice(out.Venues, func(i, j int) bool { return out.Venues[i].Venue < out.Venues[j].Venue })
	sort.Slice(out.ActiveVenues, func(i, j int) bool { return out.ActiveVenues[i] < out.ActiveVenues[j] })
	sort.Slice(out.StaleVenues, func(i, j int) bool { return out.StaleVenues[i] < out.StaleVenues[j] })
	out.Healthy = len(out.ActiveVenues) > 0
	return out
}

// Depth returns the fee-adjusted merged L2 order book across all non-stale venues.
// Pass maxLevels <= 0 to return all levels.
func (b *ConsolidatedBook) Depth(nowMs int64, maxLevels int) ConsolidatedDepth {
	now := b.resolveNow(nowMs)

	b.mu.RLock()
	bids, asks, activeCnt, staleCnt := b.collectActiveLevelsLocked(now, nil)
	b.mu.RUnlock()

	top := computeTopOfBook(b.pair, now, bids, asks, activeCnt, staleCnt)
	if maxLevels > 0 {
		if len(bids) > maxLevels {
			bids = bids[:maxLevels]
		}
		if len(asks) > maxLevels {
			asks = asks[:maxLevels]
		}
	}
	return ConsolidatedDepth{
		Top:  top,
		Bids: bids,
		Asks: asks,
	}
}

func (b *ConsolidatedBook) collectActiveLevelsLocked(
	now int64,
	exclude map[domain.VenueID]bool,
) (bids []domain.PriceLevel, asks []domain.PriceLevel, activeCnt int, staleCnt int) {
	bidCap, askCap := 0, 0
	for _, sv := range b.venues {
		if b.isStale(sv.snap.TimestampMs, now) {
			staleCnt++
			continue
		}
		if exclude[sv.snap.Venue] {
			continue
		}
		activeCnt++
		bidCap += len(sv.snap.Bids)
		askCap += len(sv.snap.Asks)
	}
	bids = make([]domain.PriceLevel, 0, bidCap)
	asks = make([]domain.PriceLevel, 0, askCap)
	for _, sv := range b.venues {
		if b.isStale(sv.snap.TimestampMs, now) || exclude[sv.snap.Venue] {
			continue
		}
		bids = append(bids, sv.snap.Bids...)
		asks = append(asks, sv.snap.Asks...)
	}

	sort.Slice(bids, func(i, j int) bool {
		if bids[i].NetPrice != bids[j].NetPrice {
			return bids[i].NetPrice > bids[j].NetPrice
		}
		if bids[i].Qty != bids[j].Qty {
			return bids[i].Qty > bids[j].Qty
		}
		return bids[i].Venue < bids[j].Venue
	})
	sort.Slice(asks, func(i, j int) bool {
		if asks[i].NetPrice != asks[j].NetPrice {
			return asks[i].NetPrice < asks[j].NetPrice
		}
		if asks[i].Qty != asks[j].Qty {
			return asks[i].Qty > asks[j].Qty
		}
		return asks[i].Venue < asks[j].Venue
	})
	return bids, asks, activeCnt, staleCnt
}

func computeTopOfBook(
	pair domain.Pair,
	now int64,
	bids, asks []domain.PriceLevel,
	activeCnt, staleCnt int,
) TopOfBook {
	top := TopOfBook{
		Pair:         pair,
		AsOfMs:       now,
		ActiveVenues: activeCnt,
		StaleVenues:  staleCnt,
	}
	if len(bids) > 0 {
		top.BestBid = bids[0].NetPrice
		top.BestBidQty = bids[0].Qty
		top.BestBidVenue = bids[0].Venue
	}
	if len(asks) > 0 {
		top.BestAsk = asks[0].NetPrice
		top.BestAskQty = asks[0].Qty
		top.BestAskVenue = asks[0].Venue
	}
	if top.BestBid > 0 && top.BestAsk > 0 {
		top.MidPrice = fixed.Mid(top.BestBid, top.BestAsk)
		if sp, err := fixed.SpreadPpm(top.BestBid, top.BestAsk); err == nil {
			top.SpreadPpm = sp
		}
		top.Crossed = top.BestBid >= top.BestAsk
	}
	return top
}

// Sweep walks the fee-adjusted consolidated L2 book for the requested baseQty.
// It applies a gas-aware pruning pass so fixed on-chain gas costs never degrade
// AllInVWAP via tiny residual dust fills on high-gas venues when zero-gas depth exists.
func (b *ConsolidatedBook) Sweep(side domain.Side, baseQty int64, nowMs int64) (SweepResult, error) {
	if err := side.Validate(); err != nil {
		return SweepResult{}, err
	}
	if baseQty <= 0 {
		return SweepResult{}, ErrInvalidQuantity
	}
	now := b.resolveNow(nowMs)

	b.mu.RLock()
	gasByVenue := make(map[domain.VenueID]int64, len(b.venues))
	for id, sv := range b.venues {
		gasByVenue[id] = sv.snap.FeeSchedule.FixedGasQuote
	}
	bids, asks, activeCnt, staleCnt := b.collectActiveLevelsLocked(now, nil)
	b.mu.RUnlock()

	if activeCnt == 0 {
		return SweepResult{}, ErrNoActiveLiquidity
	}
	top := computeTopOfBook(b.pair, now, bids, asks, activeCnt, staleCnt)
	levels := asks
	if side == domain.SideSell {
		levels = bids
	}
	if len(levels) == 0 {
		return SweepResult{}, ErrNoActiveLiquidity
	}

	best, err := executeSweep(b.pair, side, baseQty, now, top.MidPrice, levels, gasByVenue)
	if err != nil {
		return SweepResult{}, err
	}

	// Gas-aware pruning: if any touched venue carries fixed gas > 0, check whether
	// excluding it still yields a full fill with a strictly better AllInVWAP.
	if best.FullyFilled && best.TotalGasQuote > 0 {
		excluded := make(map[domain.VenueID]bool)
		improved := true
		for improved {
			improved = false
			for _, alloc := range best.Allocations {
				if alloc.GasQuote <= 0 || excluded[alloc.Venue] {
					continue
				}
				candidateExclude := make(map[domain.VenueID]bool, len(excluded)+1)
				for k, v := range excluded {
					candidateExclude[k] = v
				}
				candidateExclude[alloc.Venue] = true

				filtered := make([]domain.PriceLevel, 0, len(levels))
				for _, l := range levels {
					if !candidateExclude[l.Venue] {
						filtered = append(filtered, l)
					}
				}
				cand, cerr := executeSweep(b.pair, side, baseQty, now, top.MidPrice, filtered, gasByVenue)
				if cerr != nil || !cand.FullyFilled {
					continue
				}
				isBetter := (side == domain.SideBuy && cand.AllInVWAP < best.AllInVWAP) ||
					(side == domain.SideSell && cand.AllInVWAP > best.AllInVWAP)
				if isBetter {
					best = cand
					excluded = candidateExclude
					improved = true
					break
				}
			}
		}
	}

	return best, nil
}

func executeSweep(
	pair domain.Pair,
	side domain.Side,
	baseQty int64,
	now int64,
	midPrice int64,
	levels []domain.PriceLevel,
	gasByVenue map[domain.VenueID]int64,
) (SweepResult, error) {
	rem := baseQty
	var totalFilled int64
	var totalQuote int64

	allocMap := make(map[domain.VenueID]*VenueAllocation)
	allocOrder := make([]domain.VenueID, 0, 5)

	for _, lvl := range levels {
		if rem <= 0 {
			break
		}
		take := lvl.Qty
		if take > rem {
			take = rem
		}
		quoteNotional, err := fixed.Mul(take, lvl.NetPrice)
		if err != nil {
			return SweepResult{}, err
		}
		totalFilled, err = fixed.Add(totalFilled, take)
		if err != nil {
			return SweepResult{}, err
		}
		totalQuote, err = fixed.Add(totalQuote, quoteNotional)
		if err != nil {
			return SweepResult{}, err
		}

		alloc, exists := allocMap[lvl.Venue]
		if !exists {
			alloc = &VenueAllocation{
				Venue:     lvl.Venue,
				VenueType: lvl.VenueType,
				GasQuote:  gasByVenue[lvl.Venue],
			}
			allocMap[lvl.Venue] = alloc
			allocOrder = append(allocOrder, lvl.Venue)
		}
		alloc.FilledQty += take
		alloc.QuoteNotional += quoteNotional
		alloc.LevelsUsed++
		rem -= take
	}

	if totalFilled == 0 {
		return SweepResult{}, ErrNoActiveLiquidity
	}

	vwap, err := fixed.Div(totalQuote, totalFilled)
	if err != nil {
		return SweepResult{}, err
	}

	var totalGas int64
	allocs := make([]VenueAllocation, 0, len(allocOrder))
	for _, vid := range allocOrder {
		a := allocMap[vid]
		a.VWAP, err = fixed.Div(a.QuoteNotional, a.FilledQty)
		if err != nil {
			return SweepResult{}, err
		}
		totalGas, err = fixed.Add(totalGas, a.GasQuote)
		if err != nil {
			return SweepResult{}, err
		}
		allocs = append(allocs, *a)
	}

	allInQuote := totalQuote
	if side == domain.SideBuy {
		allInQuote, err = fixed.Add(totalQuote, totalGas)
	} else {
		allInQuote, err = fixed.Sub(totalQuote, totalGas)
	}
	if err != nil {
		return SweepResult{}, err
	}
	allInVWAP, err := fixed.Div(allInQuote, totalFilled)
	if err != nil {
		return SweepResult{}, err
	}

	var impactPpm int64
	if midPrice > 0 {
		var diff int64
		if side == domain.SideBuy {
			diff = allInVWAP - midPrice
		} else {
			diff = midPrice - allInVWAP
		}
		if imp, ierr := fixed.MulDivRound(diff, fixed.PpmScale, midPrice); ierr == nil {
			impactPpm = imp
		}
	}

	return SweepResult{
		Pair:               pair,
		Side:               side,
		AsOfMs:             now,
		RequestedQty:       baseQty,
		FilledQty:          totalFilled,
		FullyFilled:        totalFilled == baseQty,
		MidPrice:           midPrice,
		VWAP:               vwap,
		AllInVWAP:          allInVWAP,
		TotalQuoteNotional: totalQuote,
		TotalGasQuote:      totalGas,
		ImpactPpm:          impactPpm,
		Allocations:        allocs,
	}, nil
}

// BookManager manages ConsolidatedBooks across multiple FX and stablecoin pairs.
type BookManager struct {
	mu    sync.RWMutex
	cfg   Config
	books map[domain.Pair]*ConsolidatedBook
}

// NewBookManager initializes a multi-pair book manager.
func NewBookManager(cfg Config) *BookManager {
	return &BookManager{
		cfg:   cfg,
		books: make(map[domain.Pair]*ConsolidatedBook),
	}
}

// GetOrCreate returns the ConsolidatedBook for a pair, creating it if absent.
func (m *BookManager) GetOrCreate(pair domain.Pair) (*ConsolidatedBook, error) {
	m.mu.RLock()
	book, ok := m.books[pair]
	m.mu.RUnlock()
	if ok {
		return book, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if book, ok = m.books[pair]; ok {
		return book, nil
	}
	var err error
	book, err = NewConsolidatedBook(pair, m.cfg)
	if err != nil {
		return nil, err
	}
	m.books[pair] = book
	return book, nil
}

// UpdateSnapshot routes an incoming venue snapshot to the corresponding pair's book.
func (m *BookManager) UpdateSnapshot(snap domain.VenueBookSnapshot) error {
	book, err := m.GetOrCreate(snap.Pair)
	if err != nil {
		return err
	}
	return book.UpdateSnapshot(snap)
}

// Get returns an existing ConsolidatedBook if registered.
func (m *BookManager) Get(pair domain.Pair) (*ConsolidatedBook, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.books[pair]
	return b, ok
}
