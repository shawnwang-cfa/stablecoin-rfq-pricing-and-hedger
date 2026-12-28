// Package domain defines core institutional OTC FX and stablecoin market
// primitives shared across the consolidated order book, RFQ pricing engine,
// toxic-flow detector, and smart order router.
package domain

import (
	"errors"
	"fmt"
	"strings"
)

// Currency represents a supported fiat or institutional stablecoin asset.
type Currency string

const (
	USD   Currency = "USD"
	RLUSD Currency = "RLUSD"
	USDC  Currency = "USDC"
	EURC  Currency = "EURC"
	CAD   Currency = "CAD"
)

// Pair represents a tradable currency pair BASE/QUOTE (price = QUOTE per 1 BASE).
type Pair struct {
	Base  Currency
	Quote Currency
}

// String returns the canonical slash-separated symbol, e.g. "RLUSD/USDC".
func (p Pair) String() string {
	return string(p.Base) + "/" + string(p.Quote)
}

// Validate checks that Base and Quote are non-empty and distinct.
func (p Pair) Validate() error {
	if p.Base == "" || p.Quote == "" || p.Base == p.Quote {
		return fmt.Errorf("domain: invalid currency pair %q", p.String())
	}
	return nil
}

// ParsePair parses a canonical "BASE/QUOTE" symbol string.
func ParsePair(symbol string) (Pair, error) {
	parts := strings.Split(strings.TrimSpace(strings.ToUpper(symbol)), "/")
	if len(parts) != 2 {
		return Pair{}, fmt.Errorf("domain: expected BASE/QUOTE pair, got %q", symbol)
	}
	p := Pair{Base: Currency(parts[0]), Quote: Currency(parts[1])}
	if err := p.Validate(); err != nil {
		return Pair{}, err
	}
	return p, nil
}

// Standard institutional stablecoin & FX corridor pairs.
var (
	PairUSDCUSD   = Pair{Base: USDC, Quote: USD}
	PairRLUSDUSD  = Pair{Base: RLUSD, Quote: USD}
	PairRLUSDUSDC = Pair{Base: RLUSD, Quote: USDC}
	PairEURCUSDC  = Pair{Base: EURC, Quote: USDC}
	PairEURCUSD   = Pair{Base: EURC, Quote: USD}
	PairUSDCAD    = Pair{Base: USD, Quote: CAD}
	PairUSDCCAD   = Pair{Base: USDC, Quote: CAD}
)

// Side represents the execution direction from the taker/client perspective.
type Side string

const (
	// SideBuy means buying Base and paying Quote (sweeps Consolidated Asks).
	SideBuy Side = "BUY"
	// SideSell means selling Base and receiving Quote (sweeps Consolidated Bids).
	SideSell Side = "SELL"
)

// Validate verifies the side is BUY or SELL.
func (s Side) Validate() error {
	if s != SideBuy && s != SideSell {
		return fmt.Errorf("domain: invalid side %q", s)
	}
	return nil
}

// VenueID identifies an execution or liquidity venue.
type VenueID string

const (
	VenueCoinbase  VenueID = "COINBASE"
	VenueKraken    VenueID = "KRAKEN"
	VenueXRPL      VenueID = "XRPL_CLOB"
	VenueCurve     VenueID = "ETH_CURVE"
	VenueUniswapV3 VenueID = "ETH_UNISWAP_V3"
)

// VenueType classifies the microstructure of a liquidity source.
type VenueType string

const (
	VenueTypeCEXCLOB         VenueType = "CEX_CLOB"
	VenueTypeDEXCLOB         VenueType = "DEX_CLOB"
	VenueTypeCurveStableSwap VenueType = "AMM_CURVE_STABLESWAP"
	VenueTypeUniswapV3       VenueType = "AMM_UNISWAP_V3"
)

// FeeSchedule models a venue's proportional taker fee and fixed settlement/gas cost.
type FeeSchedule struct {
	// TakerFeePpm is the proportional taker fee in parts-per-million (100 ppm = 1.00 bps).
	TakerFeePpm int64
	// FixedGasQuote is the fixed transaction/gas cost denominated in Quote currency (fixed.Scale = 1e8).
	FixedGasQuote int64
}

// Validate ensures fees and gas costs are non-negative and within sane bounds.
func (f FeeSchedule) Validate() error {
	if f.TakerFeePpm < 0 || f.TakerFeePpm >= 1_000_000 {
		return errors.New("domain: taker fee ppm must be in [0, 1_000_000)")
	}
	if f.FixedGasQuote < 0 {
		return errors.New("domain: fixed gas quote must be non-negative")
	}
	return nil
}

// PriceLevel represents a single L2 depth level at a venue.
type PriceLevel struct {
	// Price is the raw venue price (Quote per 1 Base, scaled by 1e8).
	Price int64
	// NetPrice is the fee-adjusted effective price populated by the ConsolidatedBook.
	NetPrice int64
	// Qty is available Base currency quantity at this level (scaled by 1e8).
	Qty int64
	// Venue identifies the liquidity source.
	Venue VenueID
	// VenueType identifies whether the level originates from CLOB or discretized AMM curve.
	VenueType VenueType
}

// VenueBookSnapshot is an atomic L2 depth snapshot from a single venue.
type VenueBookSnapshot struct {
	Venue       VenueID
	VenueType   VenueType
	Pair        Pair
	Bids        []PriceLevel // Sorted descending by raw Price
	Asks        []PriceLevel // Sorted ascending by raw Price
	FeeSchedule FeeSchedule
	TimestampMs int64  // Unix epoch milliseconds when the venue quote was observed
	Sequence    uint64 // Monotonic venue sequence number for gap/out-of-order detection
}

// Validate performs structural sanity checks on a venue snapshot.
func (s VenueBookSnapshot) Validate() error {
	if s.Venue == "" {
		return errors.New("domain: empty venue id")
	}
	if err := s.Pair.Validate(); err != nil {
		return err
	}
	if err := s.FeeSchedule.Validate(); err != nil {
		return err
	}
	if s.TimestampMs <= 0 {
		return errors.New("domain: timestamp must be positive")
	}
	for i, lvl := range s.Bids {
		if lvl.Price <= 0 || lvl.Qty <= 0 {
			return fmt.Errorf("domain: invalid bid level %d on %s", i, s.Venue)
		}
	}
	for i, lvl := range s.Asks {
		if lvl.Price <= 0 || lvl.Qty <= 0 {
			return fmt.Errorf("domain: invalid ask level %d on %s", i, s.Venue)
		}
	}
	return nil
}
