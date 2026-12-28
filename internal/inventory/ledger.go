// Package inventory manages real-time multi-currency OTC desk balances,
// target inventory offsets, soft/hard risk limits, and normalized skew ratios
// across USD, RLUSD, USDC, EURC, and CAD.
package inventory

import (
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

var (
	// ErrHardLimitExceeded is returned when an RFQ would breach the desk's hard inventory limit.
	ErrHardLimitExceeded = errors.New("inventory: hard risk limit exceeded")
)

// CurrencyLimit defines target inventory and risk bounds for a single currency.
type CurrencyLimit struct {
	Currency  domain.Currency
	Target    int64 // Desired neutral inventory (1e8)
	SoftLimit int64 // Deviation scale used to normalize skew ratio q in [-1, 1] (1e8)
	HardLimit int64 // Absolute max deviation from target before quoting rejects that side (1e8)
}

// PositionSnapshot reports current desk inventory and risk utilization for one currency.
type PositionSnapshot struct {
	Currency      domain.Currency `json:"currency"`
	Balance       int64           `json:"balance_fixed"`
	BalanceHuman  string          `json:"balance"`
	Target        int64           `json:"target_fixed"`
	NetDeviation  int64           `json:"net_deviation_fixed"` // Balance - Target
	SoftLimit     int64           `json:"soft_limit_fixed"`
	HardLimit     int64           `json:"hard_limit_fixed"`
	SkewRatio     float64         `json:"skew_ratio"`      // (Balance - Target) / SoftLimit
	HardUtilPct   float64         `json:"hard_util_pct"`   // |NetDeviation| / HardLimit * 100
}

// Ledger maintains thread-safe real-time multi-currency desk positions.
type Ledger struct {
	mu       sync.RWMutex
	balances map[domain.Currency]int64
	limits   map[domain.Currency]CurrencyLimit
}

// NewLedger initializes an inventory ledger with institutional default limits
// for USD, RLUSD, USDC, EURC, and CAD.
func NewLedger(initial map[domain.Currency]int64, customLimits []CurrencyLimit) *Ledger {
	l := &Ledger{
		balances: make(map[domain.Currency]int64),
		limits:   make(map[domain.Currency]CurrencyLimit),
	}
	defaults := []CurrencyLimit{
		{Currency: domain.USD, Target: fixed.MustFromFloat(10_000_000), SoftLimit: fixed.MustFromFloat(5_000_000), HardLimit: fixed.MustFromFloat(15_000_000)},
		{Currency: domain.RLUSD, Target: fixed.MustFromFloat(5_000_000), SoftLimit: fixed.MustFromFloat(2_500_000), HardLimit: fixed.MustFromFloat(8_000_000)},
		{Currency: domain.USDC, Target: fixed.MustFromFloat(10_000_000), SoftLimit: fixed.MustFromFloat(5_000_000), HardLimit: fixed.MustFromFloat(15_000_000)},
		{Currency: domain.EURC, Target: fixed.MustFromFloat(5_000_000), SoftLimit: fixed.MustFromFloat(2_000_000), HardLimit: fixed.MustFromFloat(7_000_000)},
		{Currency: domain.CAD, Target: fixed.MustFromFloat(5_000_000), SoftLimit: fixed.MustFromFloat(2_000_000), HardLimit: fixed.MustFromFloat(7_000_000)},
	}
	for _, lim := range defaults {
		l.limits[lim.Currency] = lim
		l.balances[lim.Currency] = lim.Target
	}
	for _, lim := range customLimits {
		l.limits[lim.Currency] = lim
		if _, ok := l.balances[lim.Currency]; !ok {
			l.balances[lim.Currency] = lim.Target
		}
	}
	for ccy, bal := range initial {
		l.balances[ccy] = bal
	}
	return l
}

// Balance returns the current fixed-point balance of a currency.
func (l *Ledger) Balance(ccy domain.Currency) int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.balances[ccy]
}

// NetDeviation returns Balance - Target for a currency.
func (l *Ledger) NetDeviation(ccy domain.Currency) int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.balances[ccy] - l.limits[ccy].Target
}

// SkewRatio returns the normalized inventory imbalance q = (Balance - Target) / SoftLimit
// clamped to [-3.0, +3.0]. Positive q means the desk is long Base and wants to skew
// quotes lower to attract client buys and deter further client sells.
func (l *Ledger) SkewRatio(ccy domain.Currency) float64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	lim, ok := l.limits[ccy]
	if !ok || lim.SoftLimit <= 0 {
		return 0
	}
	dev := float64(l.balances[ccy] - lim.Target)
	q := dev / float64(lim.SoftLimit)
	if q > 3.0 {
		return 3.0
	}
	if q < -3.0 {
		return -3.0
	}
	return q
}

// CheckCapacity verifies whether executing a client RFQ (clientSide, baseQty, execPx)
// keeps the desk within hard risk limits or reduces an existing breach.
func (l *Ledger) CheckCapacity(pair domain.Pair, clientSide domain.Side, baseQty, execPx int64) error {
	quoteQty, err := fixed.Mul(baseQty, execPx)
	if err != nil {
		return err
	}
	// Desk side is opposite of client side.
	deltaBase := -baseQty
	deltaQuote := quoteQty
	if clientSide == domain.SideSell {
		deltaBase = baseQty
		deltaQuote = -quoteQty
	}

	l.mu.RLock()
	defer l.mu.RUnlock()
	if err := l.checkOneLocked(pair.Base, deltaBase); err != nil {
		return err
	}
	if err := l.checkOneLocked(pair.Quote, deltaQuote); err != nil {
		return err
	}
	return nil
}

func (l *Ledger) checkOneLocked(ccy domain.Currency, delta int64) error {
	lim, ok := l.limits[ccy]
	if !ok || lim.HardLimit <= 0 {
		return nil
	}
	curDev := l.balances[ccy] - lim.Target
	nextDev := curDev + delta
	absCur := curDev
	if absCur < 0 {
		absCur = -absCur
	}
	absNext := nextDev
	if absNext < 0 {
		absNext = -absNext
	}
	// Always allow risk-reducing trades that shrink deviation toward target.
	if absNext > lim.HardLimit && absNext > absCur {
		return fmt.Errorf("%w: %s post-trade deviation %s exceeds hard limit %s",
			ErrHardLimitExceeded, ccy, fixed.Format(nextDev, 2), fixed.Format(lim.HardLimit, 2))
	}
	return nil
}

// RecordClientFill atomically applies a filled client RFQ to the desk's balances.
// Client BUY -> desk sells Base (-baseQty) and receives Quote (+baseQty*execPx).
// Client SELL -> desk buys Base (+baseQty) and pays Quote (-baseQty*execPx).
func (l *Ledger) RecordClientFill(pair domain.Pair, clientSide domain.Side, baseQty, execPx int64) error {
	quoteQty, err := fixed.Mul(baseQty, execPx)
	if err != nil {
		return err
	}
	deltaBase := -baseQty
	deltaQuote := quoteQty
	if clientSide == domain.SideSell {
		deltaBase = baseQty
		deltaQuote = -quoteQty
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.checkOneLocked(pair.Base, deltaBase); err != nil {
		return err
	}
	if err := l.checkOneLocked(pair.Quote, deltaQuote); err != nil {
		return err
	}
	l.balances[pair.Base] += deltaBase
	l.balances[pair.Quote] += deltaQuote
	return nil
}

// RecordHedgeFill applies an external desk hedge fill (deskSide = BUY means desk buys Base).
func (l *Ledger) RecordHedgeFill(pair domain.Pair, deskSide domain.Side, baseQty, quoteNotional, gasQuote int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if deskSide == domain.SideBuy {
		l.balances[pair.Base] += baseQty
		l.balances[pair.Quote] -= (quoteNotional + gasQuote)
	} else {
		l.balances[pair.Base] -= baseQty
		l.balances[pair.Quote] += (quoteNotional - gasQuote)
	}
}

// Snapshot returns sorted position snapshots across all tracked currencies.
func (l *Ledger) Snapshot() []PositionSnapshot {
	l.mu.RLock()
	defer l.mu.RUnlock()

	ccys := make([]domain.Currency, 0, len(l.balances))
	for c := range l.balances {
		ccys = append(ccys, c)
	}
	sort.Slice(ccys, func(i, j int) bool { return ccys[i] < ccys[j] })

	out := make([]PositionSnapshot, 0, len(ccys))
	for _, c := range ccys {
		bal := l.balances[c]
		lim := l.limits[c]
		dev := bal - lim.Target
		var skew, util float64
		if lim.SoftLimit > 0 {
			skew = float64(dev) / float64(lim.SoftLimit)
		}
		if lim.HardLimit > 0 {
			absDev := dev
			if absDev < 0 {
				absDev = -absDev
			}
			util = (float64(absDev) / float64(lim.HardLimit)) * 100.0
		}
		out = append(out, PositionSnapshot{
			Currency:     c,
			Balance:      bal,
			BalanceHuman: fixed.Format(bal, 2),
			Target:       lim.Target,
			NetDeviation: dev,
			SoftLimit:    lim.SoftLimit,
			HardLimit:    lim.HardLimit,
			SkewRatio:    skew,
			HardUtilPct:  util,
		})
	}
	return out
}
