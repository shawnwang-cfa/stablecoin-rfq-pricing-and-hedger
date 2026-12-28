package orderbook

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

// CurvePoolParams defines a 2-asset Curve StableSwap (or rate-scaled StableSwap-NG)
// pool to be discretized into synthetic L2 price levels.
type CurvePoolParams struct {
	Venue        domain.VenueID
	Pair         domain.Pair
	ReserveBase  float64 // Pool reserve of Base token (human units, e.g. 25_000_000 RLUSD)
	ReserveQuote float64 // Pool reserve of Quote token (human units, e.g. 25_000_000 USDC)
	Amp          float64 // Amplification coefficient A (e.g. 500..2000 for stablecoins)
	// RateScale converts 1 Base into Quote normalized invariant space (1.0 for 1:1 pegs;
	// e.g. 1.0840 for EURC/USDC rate-scaled StableSwap). Defaults to 1.0 if <= 0.
	RateScale   float64
	FeeSchedule domain.FeeSchedule
	SliceSizes  []float64 // Marginal base-currency slice quantities to sample (e.g. 50k, 100k, 250k...)
	TimestampMs int64
	Sequence    uint64
}

// DefaultAMMSlices provides institutional clip increments for discretizing AMM bonding curves.
var DefaultAMMSlices = []float64{
	50_000,
	100_000,
	250_000,
	500_000,
	1_000_000,
	2_000_000,
	3_000_000,
}

// solveStableSwapD solves the 2-coin Curve StableSwap invariant D using Newton-Raphson:
//
//	4*A*(x + y) + D = 4*A*D + D^3 / (4*x*y)
func solveStableSwapD(x, y, amp float64) (float64, error) {
	if x <= 0 || y <= 0 || amp <= 0 {
		return 0, errors.New("orderbook: invalid stableswap reserves or amplification")
	}
	s := x + y
	d := s
	ann := 4.0 * amp // A * n^n for n=2
	for i := 0; i < 64; i++ {
		dp := (d * d * d) / (4.0 * x * y)
		dPrev := d
		num := (ann*s + 2.0*dp) * d
		den := (ann-1.0)*d + 3.0*dp
		d = num / den
		if math.Abs(d-dPrev) <= 1e-12*d {
			return d, nil
		}
	}
	return d, nil
}

// solveStableSwapY computes the exact conjugate reserve y' given new x', invariant D, and A
// by solving the quadratic:
//
//	y'^2 + (x' + D/(4A) - D)*y' - D^3/(16*A*x') = 0
func solveStableSwapY(xNew, d, amp float64) (float64, error) {
	if xNew <= 0 || d <= 0 || amp <= 0 {
		return 0, errors.New("orderbook: invalid stableswap get_y input")
	}
	ann := 4.0 * amp
	b := xNew + d/ann - d
	c := (d * d * d) / (4.0 * ann * xNew)
	disc := math.Sqrt(b*b + 4.0*c)
	// Numerically stable positive root avoiding catastrophic cancellation.
	if b <= 0 {
		return (-b + disc) / 2.0, nil
	}
	return (2.0 * c) / (b + disc), nil
}

// DiscretizeCurveStableSwap projects a continuous Curve StableSwap bonding curve into
// synthetic L2 Bid and Ask price levels representing exact marginal execution prices
// before proportional pool fees and fixed gas.
func DiscretizeCurveStableSwap(p CurvePoolParams) (domain.VenueBookSnapshot, error) {
	if err := p.Pair.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	if err := p.FeeSchedule.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	if p.ReserveBase <= 0 || p.ReserveQuote <= 0 || p.Amp <= 0 {
		return domain.VenueBookSnapshot{}, errors.New("orderbook: curve reserves and amp must be positive")
	}
	venue := p.Venue
	if venue == "" {
		venue = domain.VenueCurve
	}
	rate := p.RateScale
	if rate <= 0 {
		rate = 1.0
	}
	slices := p.SliceSizes
	if len(slices) == 0 {
		slices = DefaultAMMSlices
	}

	x0 := p.ReserveBase * rate
	y0 := p.ReserveQuote
	d, err := solveStableSwapD(x0, y0, p.Amp)
	if err != nil {
		return domain.VenueBookSnapshot{}, err
	}

	// Ask side: taker buys Base (removes dx from pool Base reserve, adds dy Quote).
	asks := make([]domain.PriceLevel, 0, len(slices))
	curXBase := p.ReserveBase
	curY := y0
	for _, dx := range slices {
		if dx <= 0 {
			continue
		}
		// Keep a 5% reserve safety buffer so bonding curve does not blow up to infinity.
		maxStep := curXBase * 0.95
		if dx > maxStep {
			if maxStep <= 1.0 {
				break
			}
			dx = maxStep
		}
		nextXBase := curXBase - dx
		nextY, err := solveStableSwapY(nextXBase*rate, d, p.Amp)
		if err != nil || nextY <= curY {
			break
		}
		dy := nextY - curY
		marginalPx := dy / dx
		pxFixed, err := fixed.FromFloat(marginalPx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qtyFixed, err := fixed.FromFloat(dx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		asks = append(asks, domain.PriceLevel{
			Price:     pxFixed,
			Qty:       qtyFixed,
			Venue:     venue,
			VenueType: domain.VenueTypeCurveStableSwap,
		})
		curXBase = nextXBase
		curY = nextY
	}

	// Bid side: taker sells Base (adds dx to pool Base reserve, removes dy Quote).
	bids := make([]domain.PriceLevel, 0, len(slices))
	curXBase = p.ReserveBase
	curY = y0
	for _, dx := range slices {
		if dx <= 0 {
			continue
		}
		nextXBase := curXBase + dx
		nextY, err := solveStableSwapY(nextXBase*rate, d, p.Amp)
		if err != nil || nextY >= curY || nextY <= y0*0.05 {
			break
		}
		dy := curY - nextY
		marginalPx := dy / dx
		pxFixed, err := fixed.FromFloat(marginalPx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qtyFixed, err := fixed.FromFloat(dx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		bids = append(bids, domain.PriceLevel{
			Price:     pxFixed,
			Qty:       qtyFixed,
			Venue:     venue,
			VenueType: domain.VenueTypeCurveStableSwap,
		})
		curXBase = nextXBase
		curY = nextY
	}

	snap := domain.VenueBookSnapshot{
		Venue:       venue,
		VenueType:   domain.VenueTypeCurveStableSwap,
		Pair:        p.Pair,
		Bids:        bids,
		Asks:        asks,
		FeeSchedule: p.FeeSchedule,
		TimestampMs: p.TimestampMs,
		Sequence:    p.Sequence,
	}
	if err := snap.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	return snap, nil
}

// UniswapV3Band defines a concentrated liquidity position active over [PriceLower, PriceUpper].
type UniswapV3Band struct {
	PriceLower float64 // Lower tick price (Quote per 1 Base)
	PriceUpper float64 // Upper tick price (Quote per 1 Base)
	Liquidity  float64 // Virtual liquidity L = sqrt(x_virt * y_virt)
}

// UniswapV3PoolParams defines a Uniswap v3 pool state across multiple concentrated tick bands.
type UniswapV3PoolParams struct {
	Venue        domain.VenueID
	Pair         domain.Pair
	CurrentPrice float64 // Current pool spot price (Quote per 1 Base)
	Bands        []UniswapV3Band
	FeeSchedule  domain.FeeSchedule
	SliceSizes   []float64
	TimestampMs  int64
	Sequence     uint64
}

// DiscretizeUniswapV3 projects a multi-band Uniswap v3 concentrated liquidity curve
// into synthetic L2 Bid and Ask price levels by walking exact sqrt-price tick intervals.
func DiscretizeUniswapV3(p UniswapV3PoolParams) (domain.VenueBookSnapshot, error) {
	if err := p.Pair.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	if err := p.FeeSchedule.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	if p.CurrentPrice <= 0 {
		return domain.VenueBookSnapshot{}, errors.New("orderbook: uniswap v3 current price must be positive")
	}
	if len(p.Bands) == 0 {
		return domain.VenueBookSnapshot{}, errors.New("orderbook: uniswap v3 requires at least one liquidity band")
	}
	for i, b := range p.Bands {
		if b.PriceLower <= 0 || b.PriceUpper <= b.PriceLower || b.Liquidity <= 0 {
			return domain.VenueBookSnapshot{}, fmt.Errorf("orderbook: invalid uniswap v3 band %d", i)
		}
	}

	venue := p.Venue
	if venue == "" {
		venue = domain.VenueUniswapV3
	}
	slices := p.SliceSizes
	if len(slices) == 0 {
		slices = DefaultAMMSlices
	}

	// Build sorted unique sqrt-price boundary points including sqrt(CurrentPrice).
	sqrtCur := math.Sqrt(p.CurrentPrice)
	points := make([]float64, 0, len(p.Bands)*2+1)
	points = append(points, sqrtCur)
	for _, b := range p.Bands {
		points = append(points, math.Sqrt(b.PriceLower), math.Sqrt(b.PriceUpper))
	}
	sort.Float64s(points)
	uniq := points[:0]
	for _, pt := range points {
		if len(uniq) == 0 || math.Abs(pt-uniq[len(uniq)-1]) > 1e-12*pt {
			uniq = append(uniq, pt)
		}
	}

	activeLiquidity := func(sqrtLow, sqrtHigh float64) float64 {
		midP := ((sqrtLow + sqrtHigh) / 2.0)
		midP = midP * midP
		totalL := 0.0
		for _, b := range p.Bands {
			if midP > b.PriceLower && midP < b.PriceUpper {
				totalL += b.Liquidity
			}
		}
		return totalL
	}

	// Locate current index in unique tick boundaries.
	curIdx := 0
	for i, pt := range uniq {
		if math.Abs(pt-sqrtCur) <= 1e-12*sqrtCur {
			curIdx = i
			break
		}
	}

	// Ask side: taker buys Base -> price rises from sqrtCur across upper boundaries.
	asks := make([]domain.PriceLevel, 0, len(slices))
	askSqrt := sqrtCur
	askSeg := curIdx // segment [uniq[askSeg], uniq[askSeg+1]]
	for _, targetDx := range slices {
		if targetDx <= 0 {
			continue
		}
		remDx := targetDx
		filledDx := 0.0
		totalDy := 0.0
		for remDx > 1e-9 && askSeg < len(uniq)-1 {
			segUpper := uniq[askSeg+1]
			if askSqrt >= segUpper-1e-15 {
				askSeg++
				continue
			}
			liq := activeLiquidity(askSqrt, segUpper)
			if liq <= 0 {
				// No liquidity in this gap; jump to next tick boundary.
				askSqrt = segUpper
				askSeg++
				continue
			}
			// Base available from askSqrt to segUpper: dx = L * (1/sqrtA - 1/sqrtB)
			maxSegDx := liq * (1.0/askSqrt - 1.0/segUpper)
			if remDx < maxSegDx {
				invNext := 1.0/askSqrt - remDx/liq
				nextSqrt := 1.0 / invNext
				dy := liq * (nextSqrt - askSqrt)
				filledDx += remDx
				totalDy += dy
				askSqrt = nextSqrt
				remDx = 0
			} else {
				dy := liq * (segUpper - askSqrt)
				filledDx += maxSegDx
				totalDy += dy
				remDx -= maxSegDx
				askSqrt = segUpper
				askSeg++
			}
		}
		if filledDx <= 1e-6 {
			break
		}
		pxFixed, err := fixed.FromFloat(totalDy / filledDx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qtyFixed, err := fixed.FromFloat(filledDx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		asks = append(asks, domain.PriceLevel{
			Price:     pxFixed,
			Qty:       qtyFixed,
			Venue:     venue,
			VenueType: domain.VenueTypeUniswapV3,
		})
	}

	// Bid side: taker sells Base -> price falls from sqrtCur across lower boundaries.
	bids := make([]domain.PriceLevel, 0, len(slices))
	bidSqrt := sqrtCur
	bidSeg := curIdx - 1 // segment [uniq[bidSeg], uniq[bidSeg+1]]
	for _, targetDx := range slices {
		if targetDx <= 0 {
			continue
		}
		remDx := targetDx
		filledDx := 0.0
		totalDy := 0.0
		for remDx > 1e-9 && bidSeg >= 0 {
			segLower := uniq[bidSeg]
			if bidSqrt <= segLower+1e-15 {
				bidSeg--
				continue
			}
			liq := activeLiquidity(segLower, bidSqrt)
			if liq <= 0 {
				bidSqrt = segLower
				bidSeg--
				continue
			}
			// Base absorbed from bidSqrt down to segLower: dx = L * (1/sqrtLower - 1/sqrtCur)
			maxSegDx := liq * (1.0/segLower - 1.0/bidSqrt)
			if remDx < maxSegDx {
				invNext := 1.0/bidSqrt + remDx/liq
				nextSqrt := 1.0 / invNext
				dy := liq * (bidSqrt - nextSqrt)
				filledDx += remDx
				totalDy += dy
				bidSqrt = nextSqrt
				remDx = 0
			} else {
				dy := liq * (bidSqrt - segLower)
				filledDx += maxSegDx
				totalDy += dy
				remDx -= maxSegDx
				bidSqrt = segLower
				bidSeg--
			}
		}
		if filledDx <= 1e-6 {
			break
		}
		pxFixed, err := fixed.FromFloat(totalDy / filledDx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qtyFixed, err := fixed.FromFloat(filledDx)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		bids = append(bids, domain.PriceLevel{
			Price:     pxFixed,
			Qty:       qtyFixed,
			Venue:     venue,
			VenueType: domain.VenueTypeUniswapV3,
		})
	}

	snap := domain.VenueBookSnapshot{
		Venue:       venue,
		VenueType:   domain.VenueTypeUniswapV3,
		Pair:        p.Pair,
		Bids:        bids,
		Asks:        asks,
		FeeSchedule: p.FeeSchedule,
		TimestampMs: p.TimestampMs,
		Sequence:    p.Sequence,
	}
	if err := snap.Validate(); err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	return snap, nil
}
