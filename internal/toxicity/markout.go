package toxicity

import (
	"math"
	"sort"
	"sync"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
)

// DefaultMarkoutHorizonsMs are standard institutional e-FX markout windows: +1s, +5s, +30s, +60s.
var DefaultMarkoutHorizonsMs = []int64{1_000, 5_000, 30_000, 60_000}

type pendingFill struct {
	clientID     string
	pair         domain.Pair
	clientSide   domain.Side
	refMid       int64
	execPrice    int64
	filledAtMs   int64
	recordedMask uint8 // bitmask of horizons already observed
}

// ClientScorecard summarizes a counterparty's multi-horizon desk markout statistics.
type ClientScorecard struct {
	ClientID            string           `json:"client_id"`
	TotalFills          int              `json:"total_fills"`
	AvgDeskMarkoutPpm   map[int64]int64  `json:"avg_desk_markout_ppm"`   // horizonMs -> mean desk markout (negative = toxic!)
	AdverseSelectionPpm int64            `json:"adverse_selection_ppm"`  // positive ppm penalty when client consistently beats mid
}

type clientAccum struct {
	fills   int
	sumPpm  map[int64]float64
	cnt     map[int64]int
}

// MarkoutTracker tracks post-fill mid-price drift across +1s/+5s/+30s/+60s per counterparty.
type MarkoutTracker struct {
	mu       sync.RWMutex
	horizons []int64
	pending  []pendingFill
	clients  map[string]*clientAccum
}

// NewMarkoutTracker creates a multi-horizon counterparty markout tracker.
func NewMarkoutTracker(horizonsMs []int64) *MarkoutTracker {
	h := horizonsMs
	if len(h) == 0 {
		h = DefaultMarkoutHorizonsMs
	}
	cp := make([]int64, len(h))
	copy(cp, h)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return &MarkoutTracker{
		horizons: cp,
		clients:  make(map[string]*clientAccum),
	}
}

// OnFill registers an executed RFQ fill for subsequent markout observation.
func (m *MarkoutTracker) OnFill(rec rfq.FillReceipt) {
	if rec.ReferenceMid <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	acc, ok := m.clients[rec.ClientID]
	if !ok {
		acc = &clientAccum{
			sumPpm: make(map[int64]float64),
			cnt:    make(map[int64]int),
		}
		m.clients[rec.ClientID] = acc
	}
	acc.fills++

	m.pending = append(m.pending, pendingFill{
		clientID:   rec.ClientID,
		pair:       rec.Pair,
		clientSide: rec.Side,
		refMid:     rec.ReferenceMid,
		execPrice:  rec.ExecPrice,
		filledAtMs: rec.ExecutedAtMs,
	})
}

// ObserveMid updates all open fills for pair whose horizon deadlines have elapsed at nowMs.
func (m *MarkoutTracker) ObserveMid(pair domain.Pair, midPrice int64, nowMs int64) {
	if midPrice <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	fullMask := uint8((1 << len(m.horizons)) - 1)
	kept := m.pending[:0]

	for i := range m.pending {
		pf := &m.pending[i]
		if pf.pair != pair {
			kept = append(kept, *pf)
			continue
		}
		elapsed := nowMs - pf.filledAtMs
		for idx, h := range m.horizons {
			bit := uint8(1 << idx)
			if (pf.recordedMask&bit) != 0 || elapsed < h {
				continue
			}
			// Desk markout:
			// Client BUY (desk sold): desk profits if future mid < refMid -> (refMid - midPrice)/refMid.
			// Client SELL (desk bought): desk profits if future mid > refMid -> (midPrice - refMid)/refMid.
			var drift int64
			if pf.clientSide == domain.SideBuy {
				drift = pf.refMid - midPrice
			} else {
				drift = midPrice - pf.refMid
			}
			ppm := (float64(drift) / float64(pf.refMid)) * float64(fixed.PpmScale)
			acc := m.clients[pf.clientID]
			acc.sumPpm[h] += ppm
			acc.cnt[h]++
			pf.recordedMask |= bit
		}
		if pf.recordedMask != fullMask {
			kept = append(kept, *pf)
		}
	}
	m.pending = kept
}

// Scorecard returns the toxicity scorecard for a specific counterparty.
func (m *MarkoutTracker) Scorecard(clientID string) ClientScorecard {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sc := ClientScorecard{
		ClientID:          clientID,
		AvgDeskMarkoutPpm: make(map[int64]int64, len(m.horizons)),
	}
	acc, ok := m.clients[clientID]
	if !ok {
		return sc
	}
	sc.TotalFills = acc.fills

	var worstNeg float64
	for _, h := range m.horizons {
		if c := acc.cnt[h]; c > 0 {
			avg := acc.sumPpm[h] / float64(c)
			sc.AvgDeskMarkoutPpm[h] = int64(math.Round(avg))
			if avg < worstNeg {
				worstNeg = avg
			}
		}
	}
	// AdverseSelectionPpm is positive when the desk loses money post-trade to this client.
	if worstNeg < 0 {
		sc.AdverseSelectionPpm = int64(math.Round(-worstNeg))
	}
	return sc
}

// AllScorecards returns sorted toxicity scorecards across all observed clients.
func (m *MarkoutTracker) AllScorecards() []ClientScorecard {
	m.mu.RLock()
	ids := make([]string, 0, len(m.clients))
	for id := range m.clients {
		ids = append(ids, id)
	}
	m.mu.RUnlock()

	sort.Strings(ids)
	out := make([]ClientScorecard, 0, len(ids))
	for _, id := range ids {
		out = append(out, m.Scorecard(id))
	}
	return out
}
