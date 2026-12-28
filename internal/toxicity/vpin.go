// Package toxicity implements real-time institutional adverse-selection
// defenses: Volume-Synchronized Probability of Informed Trading (VPIN),
// multi-horizon counterparty markout analysis (+1s/+5s/+30s/+60s), stablecoin
// depeg protection, and a dynamic pricer.Guardrail implementation.
package toxicity

import (
	"math"
	"sync"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
)

type volumeBucket struct {
	buyVol  float64
	sellVol float64
}

// VPINCalculator tracks rolling Volume-Synchronized Probability of Informed Trading
// (Easley, Lopez de Prado, O'Hara) over fixed-volume buckets.
type VPINCalculator struct {
	mu           sync.RWMutex
	bucketVolume float64
	windowSize   int
	sigmaPrice   float64
	buckets      []volumeBucket
	curBuy       float64
	curSell      float64
	curVol       float64
}

// NewVPINCalculator constructs a VPIN monitor with equal-volume buckets.
func NewVPINCalculator(bucketVolume float64, windowSize int, sigmaPrice float64) *VPINCalculator {
	if bucketVolume <= 0 {
		bucketVolume = 500_000
	}
	if windowSize <= 0 {
		windowSize = 20
	}
	if sigmaPrice <= 0 {
		sigmaPrice = 0.0005 // 5 bps typical price change scale
	}
	return &VPINCalculator{
		bucketVolume: bucketVolume,
		windowSize:   windowSize,
		sigmaPrice:   sigmaPrice,
		buckets:      make([]volumeBucket, 0, windowSize),
	}
}

// RecordSignedVolume ingests volume whose aggressor side (BUY/SELL) is explicitly known
// (e.g., filled OTC RFQs or classified CEX aggressor prints).
func (v *VPINCalculator) RecordSignedVolume(side domain.Side, volume float64) {
	if volume <= 0 {
		return
	}
	buyFrac := 1.0
	if side == domain.SideSell {
		buyFrac = 0.0
	}
	v.ingest(volume, buyFrac)
}

// RecordBulkVolume classifies an unsigned trade bar using Bulk Volume Classification (BVC):
//
//	buyFrac = Phi(deltaPrice / sigmaPrice)
func (v *VPINCalculator) RecordBulkVolume(volume float64, deltaPrice float64) {
	if volume <= 0 {
		return
	}
	z := deltaPrice / v.sigmaPrice
	buyFrac := 0.5 * (1.0 + math.Erf(z/math.Sqrt2))
	v.ingest(volume, buyFrac)
}

func (v *VPINCalculator) ingest(volume, buyFrac float64) {
	v.mu.Lock()
	defer v.mu.Unlock()

	rem := volume
	for rem > 1e-9 {
		space := v.bucketVolume - v.curVol
		take := rem
		if take > space {
			take = space
		}
		v.curBuy += take * buyFrac
		v.curSell += take * (1.0 - buyFrac)
		v.curVol += take
		rem -= take

		if v.curVol >= v.bucketVolume-1e-9 {
			v.buckets = append(v.buckets, volumeBucket{buyVol: v.curBuy, sellVol: v.curSell})
			if len(v.buckets) > v.windowSize {
				v.buckets = v.buckets[len(v.buckets)-v.windowSize:]
			}
			v.curBuy = 0
			v.curSell = 0
			v.curVol = 0
		}
	}
}

// Score returns the current VPIN in [0, 1] with a 4-bucket minimum warmup denominator
// so a single opening trade cannot falsely spike VPIN to 1.0 and halt benign flow.
func (v *VPINCalculator) Score() float64 {
	v.mu.RLock()
	defer v.mu.RUnlock()

	if len(v.buckets) == 0 {
		return 0
	}
	var sumImb float64
	for _, b := range v.buckets {
		sumImb += math.Abs(b.buyVol - b.sellVol)
	}
	denom := len(v.buckets)
	minWarmup := 4
	if v.windowSize < minWarmup {
		minWarmup = v.windowSize
	}
	if denom < minWarmup {
		denom = minWarmup
	}
	return sumImb / (float64(denom) * v.bucketVolume)
}

// CompletedBuckets returns the number of full volume buckets currently in the rolling window.
func (v *VPINCalculator) CompletedBuckets() int {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return len(v.buckets)
}
