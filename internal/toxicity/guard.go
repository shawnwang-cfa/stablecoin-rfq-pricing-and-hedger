package toxicity

import (
	"fmt"
	"math"
	"sync"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
)

// GuardConfig parameterizes VPIN spread scaling, client markout penalties, and stablecoin depeg breakers.
type GuardConfig struct {
	VPINWarnThreshold     float64 // Start widening spreads above this VPIN (default 0.50)
	VPINHaltThreshold     float64 // Halt auto-quoting above this VPIN (default 0.90)
	MaxVPINSpreadMult     float64 // Max spread multiplier at high VPIN (default 3.5x)
	MarkoutPenaltyFactor  float64 // Multiplier applied to client AdverseSelectionPpm (default 1.25)
	MaxClientSurchargePpm int64   // Cap on per-client toxicity add-on in ppm (default 2500 = 25 bps)
	DepegWarnPpm          int64   // Stablecoin |mid - 1.0| warning threshold in ppm (default 1500 = 15 bps)
	DepegHaltPpm          int64   // Stablecoin |mid - 1.0| circuit breaker in ppm (default 10000 = 100 bps)
	BaseMaxClip           int64   // Baseline max clip used for dynamic throttling (default 10M)
}

// DefaultGuardConfig returns institutional OTC desk risk thresholds.
func DefaultGuardConfig() GuardConfig {
	return GuardConfig{
		VPINWarnThreshold:     0.50,
		VPINHaltThreshold:     0.90,
		MaxVPINSpreadMult:     3.5,
		MarkoutPenaltyFactor:  1.25,
		MaxClientSurchargePpm: 2500, // 25 bps max surcharge
		DepegWarnPpm:          1500, // 15 bps depeg warning
		DepegHaltPpm:          10000, // 100 bps depeg halt
		BaseMaxClip:           fixed.MustFromFloat(10_000_000),
	}
}

// DynamicGuard implements pricer.Guardrail by combining VPIN, counterparty markout,
// stablecoin depeg detection, and an operational kill-switch.
type DynamicGuard struct {
	cfg     GuardConfig
	vpin    *VPINCalculator
	markout *MarkoutTracker

	mu         sync.RWMutex
	killActive bool
	killReason string
}

// NewDynamicGuard constructs a real-time toxic-flow guardrail.
func NewDynamicGuard(vpin *VPINCalculator, markout *MarkoutTracker, cfg GuardConfig) *DynamicGuard {
	if cfg.VPINWarnThreshold <= 0 {
		cfg = DefaultGuardConfig()
	}
	if cfg.BaseMaxClip <= 0 {
		cfg.BaseMaxClip = fixed.MustFromFloat(10_000_000)
	}
	return &DynamicGuard{
		cfg:     cfg,
		vpin:    vpin,
		markout: markout,
	}
}

// SetKillSwitch manually engages or disengages the desk's quoting kill-switch.
func (g *DynamicGuard) SetKillSwitch(active bool, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.killActive = active
	g.killReason = reason
}

// Evaluate implements pricer.Guardrail.
func (g *DynamicGuard) Evaluate(
	clientID string,
	pair domain.Pair,
	side domain.Side,
	midPrice int64,
	_ int64,
) pricer.GuardrailDecision {
	g.mu.RLock()
	killed := g.killActive
	kReason := g.killReason
	g.mu.RUnlock()

	if killed {
		return pricer.GuardrailDecision{HaltQuoting: true, HaltReason: "kill-switch: " + kReason}
	}

	dec := pricer.GuardrailDecision{SpreadMultiplier: 1.0}

	// 1. Stablecoin peg deviation guard for 1:1 USD pairs.
	if isUSDPegPair(pair) && midPrice > 0 {
		dev := midPrice - fixed.Scale
		if dev < 0 {
			dev = -dev
		}
		devPpm, _ := fixed.MulDivRound(dev, fixed.PpmScale, fixed.Scale)
		if devPpm >= g.cfg.DepegHaltPpm {
			return pricer.GuardrailDecision{
				HaltQuoting: true,
				HaltReason:  fmt.Sprintf("stablecoin depeg halt: %s deviation %s", pair, fixed.FormatBps(devPpm)),
			}
		}
		if devPpm >= g.cfg.DepegWarnPpm {
			// Escalate spread & throttle clip size during active micro-depeg.
			ratio := float64(devPpm-g.cfg.DepegWarnPpm) / float64(g.cfg.DepegHaltPpm-g.cfg.DepegWarnPpm)
			dec.SpreadMultiplier = math.Max(dec.SpreadMultiplier, 1.5+2.0*ratio)
			// Extra one-sided protection when clients dump a depegging stablecoin onto the desk.
			if (midPrice < fixed.Scale && side == domain.SideSell) || (midPrice > fixed.Scale && side == domain.SideBuy) {
				dec.ExtraSpreadPpm += devPpm / 2
			}
			dec.MaxClipOverride = g.cfg.BaseMaxClip / 4
		}
	}

	// 2. VPIN real-time order-flow toxicity defense.
	if g.vpin != nil {
		score := g.vpin.Score()
		if score >= g.cfg.VPINHaltThreshold {
			return pricer.GuardrailDecision{
				HaltQuoting: true,
				HaltReason:  fmt.Sprintf("vpin toxic flow halt: vpin=%.3f >= %.2f", score, g.cfg.VPINHaltThreshold),
			}
		}
		if score > g.cfg.VPINWarnThreshold {
			norm := (score - g.cfg.VPINWarnThreshold) / (g.cfg.VPINHaltThreshold - g.cfg.VPINWarnThreshold)
			mult := 1.0 + norm*(g.cfg.MaxVPINSpreadMult-1.0)
			if mult > dec.SpreadMultiplier {
				dec.SpreadMultiplier = mult
			}
			throttled := int64(float64(g.cfg.BaseMaxClip) * (1.0 - 0.75*norm))
			if throttled < fixed.MustFromFloat(250_000) {
				throttled = fixed.MustFromFloat(250_000)
			}
			if dec.MaxClipOverride == 0 || throttled < dec.MaxClipOverride {
				dec.MaxClipOverride = throttled
			}
		}
	}

	// 3. Per-client Markout adverse-selection surcharge.
	if g.markout != nil && clientID != "" {
		sc := g.markout.Scorecard(clientID)
		if sc.AdverseSelectionPpm > 0 {
			surcharge := int64(math.Round(float64(sc.AdverseSelectionPpm) * g.cfg.MarkoutPenaltyFactor))
			if surcharge > g.cfg.MaxClientSurchargePpm {
				surcharge = g.cfg.MaxClientSurchargePpm
			}
			dec.ExtraSpreadPpm += surcharge
		}
	}

	return dec
}

func isUSDPegPair(p domain.Pair) bool {
	isUSD := func(c domain.Currency) bool {
		return c == domain.USD || c == domain.USDC || c == domain.RLUSD
	}
	return isUSD(p.Base) && isUSD(p.Quote)
}
