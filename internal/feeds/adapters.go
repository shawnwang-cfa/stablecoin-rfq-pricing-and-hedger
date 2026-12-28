package feeds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

// ParseCoinbaseL2 parses Coinbase Exchange REST /products/{id}/book?level=2 or WS snapshot
// JSON payloads into a normalized VenueBookSnapshot.
func ParseCoinbaseL2(
	raw []byte,
	pair domain.Pair,
	fees domain.FeeSchedule,
	nowMs int64,
	seq uint64,
) (domain.VenueBookSnapshot, error) {
	var msg struct {
		Sequence uint64          `json:"sequence"`
		Bids     [][]interface{} `json:"bids"`
		Asks     [][]interface{} `json:"asks"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return domain.VenueBookSnapshot{}, fmt.Errorf("feeds: coinbase json: %w", err)
	}
	if msg.Sequence > 0 {
		seq = msg.Sequence
	}
	bids, err := parseStringTupleLevels(msg.Bids, domain.VenueCoinbase, domain.VenueTypeCEXCLOB, 20)
	if err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	asks, err := parseStringTupleLevels(msg.Asks, domain.VenueCoinbase, domain.VenueTypeCEXCLOB, 20)
	if err != nil {
		return domain.VenueBookSnapshot{}, err
	}
	snap := domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        pair,
		Bids:        bids,
		Asks:        asks,
		FeeSchedule: fees,
		TimestampMs: nowMs,
		Sequence:    seq,
	}
	return snap, snap.Validate()
}

// ParseKrakenV2Book parses Kraken WebSocket v2 "book" snapshot payloads into VenueBookSnapshot.
func ParseKrakenV2Book(
	raw []byte,
	pair domain.Pair,
	fees domain.FeeSchedule,
	nowMs int64,
	seq uint64,
) (domain.VenueBookSnapshot, error) {
	var msg struct {
		Channel string `json:"channel"`
		Type    string `json:"type"`
		Data    []struct {
			Symbol   string `json:"symbol"`
			Checksum uint64 `json:"checksum"`
			Bids     []struct {
				Price float64 `json:"price"`
				Qty   float64 `json:"qty"`
			} `json:"bids"`
			Asks []struct {
				Price float64 `json:"price"`
				Qty   float64 `json:"qty"`
			} `json:"asks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return domain.VenueBookSnapshot{}, fmt.Errorf("feeds: kraken v2 json: %w", err)
	}
	if len(msg.Data) == 0 {
		return domain.VenueBookSnapshot{}, errors.New("feeds: kraken v2 empty data")
	}
	d := msg.Data[0]
	bids := make([]domain.PriceLevel, 0, len(d.Bids))
	for _, b := range d.Bids {
		if b.Price <= 0 || b.Qty <= 0 {
			continue
		}
		px, err := fixed.FromFloat(b.Price)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qty, err := fixed.FromFloat(b.Qty)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		bids = append(bids, domain.PriceLevel{
			Price:     px,
			Qty:       qty,
			Venue:     domain.VenueKraken,
			VenueType: domain.VenueTypeCEXCLOB,
		})
	}
	asks := make([]domain.PriceLevel, 0, len(d.Asks))
	for _, a := range d.Asks {
		if a.Price <= 0 || a.Qty <= 0 {
			continue
		}
		px, err := fixed.FromFloat(a.Price)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		qty, err := fixed.FromFloat(a.Qty)
		if err != nil {
			return domain.VenueBookSnapshot{}, err
		}
		asks = append(asks, domain.PriceLevel{
			Price:     px,
			Qty:       qty,
			Venue:     domain.VenueKraken,
			VenueType: domain.VenueTypeCEXCLOB,
		})
	}
	snap := domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        pair,
		Bids:        bids,
		Asks:        asks,
		FeeSchedule: fees,
		TimestampMs: nowMs,
		Sequence:    seq,
	}
	return snap, snap.Validate()
}

// ParseXRPLBookOffers parses XRPL JSON-RPC `book_offers` responses for ask and bid sides
// into a unified VenueBookSnapshot.
// In XRPL, an ask offer on BASE/QUOTE has TakerGets=Base and TakerPays=Quote (price = Pays/Gets).
// A bid offer has TakerGets=Quote and TakerPays=Base (price = Gets/Pays).
func ParseXRPLBookOffers(
	askRaw, bidRaw []byte,
	pair domain.Pair,
	fees domain.FeeSchedule,
	nowMs int64,
) (domain.VenueBookSnapshot, error) {
	type xrplOffer struct {
		TakerGets json.RawMessage `json:"TakerGets"`
		TakerPays json.RawMessage `json:"TakerPays"`
	}
	type xrplResp struct {
		Result struct {
			LedgerCurrentIndex uint64      `json:"ledger_current_index"`
			LedgerIndex        uint64      `json:"ledger_index"`
			Offers             []xrplOffer `json:"offers"`
		} `json:"result"`
	}

	var askMsg, bidMsg xrplResp
	if len(askRaw) > 0 {
		if err := json.Unmarshal(askRaw, &askMsg); err != nil {
			return domain.VenueBookSnapshot{}, fmt.Errorf("feeds: xrpl ask offers: %w", err)
		}
	}
	if len(bidRaw) > 0 {
		if err := json.Unmarshal(bidRaw, &bidMsg); err != nil {
			return domain.VenueBookSnapshot{}, fmt.Errorf("feeds: xrpl bid offers: %w", err)
		}
	}

	asks := make([]domain.PriceLevel, 0, len(askMsg.Result.Offers))
	for _, o := range askMsg.Result.Offers {
		gets, err := parseXRPLAmount(o.TakerGets)
		if err != nil || gets <= 0 {
			continue
		}
		pays, err := parseXRPLAmount(o.TakerPays)
		if err != nil || pays <= 0 {
			continue
		}
		px, err := fixed.FromFloat(pays / gets)
		if err != nil {
			continue
		}
		qty, err := fixed.FromFloat(gets)
		if err != nil {
			continue
		}
		asks = append(asks, domain.PriceLevel{
			Price:     px,
			Qty:       qty,
			Venue:     domain.VenueXRPL,
			VenueType: domain.VenueTypeDEXCLOB,
		})
	}

	bids := make([]domain.PriceLevel, 0, len(bidMsg.Result.Offers))
	for _, o := range bidMsg.Result.Offers {
		gets, err := parseXRPLAmount(o.TakerGets) // Quote
		if err != nil || gets <= 0 {
			continue
		}
		pays, err := parseXRPLAmount(o.TakerPays) // Base
		if err != nil || pays <= 0 {
			continue
		}
		px, err := fixed.FromFloat(gets / pays)
		if err != nil {
			continue
		}
		qty, err := fixed.FromFloat(pays)
		if err != nil {
			continue
		}
		bids = append(bids, domain.PriceLevel{
			Price:     px,
			Qty:       qty,
			Venue:     domain.VenueXRPL,
			VenueType: domain.VenueTypeDEXCLOB,
		})
	}

	seq := askMsg.Result.LedgerIndex
	if seq == 0 {
		seq = askMsg.Result.LedgerCurrentIndex
	}
	if bidMsg.Result.LedgerIndex > seq {
		seq = bidMsg.Result.LedgerIndex
	}
	if seq == 0 {
		seq = uint64(nowMs)
	}

	snap := domain.VenueBookSnapshot{
		Venue:       domain.VenueXRPL,
		VenueType:   domain.VenueTypeDEXCLOB,
		Pair:        pair,
		Bids:        bids,
		Asks:        asks,
		FeeSchedule: fees,
		TimestampMs: nowMs,
		Sequence:    seq,
	}
	return snap, snap.Validate()
}

func parseXRPLAmount(raw json.RawMessage) (float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, errors.New("empty xrpl amount")
	}
	// Native XRP is encoded as string drops (1 XRP = 1e6 drops).
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		drops, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		return drops / 1_000_000.0, nil
	}
	var iou struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(trimmed, &iou); err != nil {
		return 0, err
	}
	return strconv.ParseFloat(iou.Value, 64)
}

func parseStringTupleLevels(
	rows [][]interface{},
	venue domain.VenueID,
	vtype domain.VenueType,
	limit int,
) ([]domain.PriceLevel, error) {
	n := len(rows)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]domain.PriceLevel, 0, n)
	for i := 0; i < n; i++ {
		if len(rows[i]) < 2 {
			continue
		}
		pf, err := toFloat(rows[i][0])
		if err != nil || pf <= 0 {
			continue
		}
		qf, err := toFloat(rows[i][1])
		if err != nil || qf <= 0 {
			continue
		}
		px, err := fixed.FromFloat(pf)
		if err != nil {
			return nil, err
		}
		qty, err := fixed.FromFloat(qf)
		if err != nil {
			return nil, err
		}
		out = append(out, domain.PriceLevel{
			Price:     px,
			Qty:       qty,
			Venue:     venue,
			VenueType: vtype,
		})
	}
	return out, nil
}

func toFloat(v interface{}) (float64, error) {
	switch t := v.(type) {
	case string:
		return strconv.ParseFloat(strings.TrimSpace(t), 64)
	case float64:
		return t, nil
	default:
		return 0, fmt.Errorf("unsupported numeric type %T", v)
	}
}

// CoinbaseRESTFeed polls Coinbase Exchange public L2 depth REST endpoint on an interval.
type CoinbaseRESTFeed struct {
	ProductID    string // e.g. "USDC-USD", "EURC-USDC"
	Pair         domain.Pair
	Fees         domain.FeeSchedule
	PollInterval time.Duration
	Endpoint     string // defaults to https://api.exchange.coinbase.com
	Client       *http.Client
}

// Venue implements Feed.
func (f *CoinbaseRESTFeed) Venue() domain.VenueID { return domain.VenueCoinbase }

// Run polls Coinbase Exchange L2 book snapshots until ctx is canceled.
func (f *CoinbaseRESTFeed) Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error {
	endpoint := f.Endpoint
	if endpoint == "" {
		endpoint = "https://api.exchange.coinbase.com"
	}
	interval := f.PollInterval
	if interval <= 0 {
		interval = 1000 * time.Millisecond
	}
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}

	var seq uint64
	fetchOnce := func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			fmt.Sprintf("%s/products/%s/book?level=2", strings.TrimRight(endpoint, "/"), f.ProductID), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "stablecoin-rfq-pricing-and-hedger/0.2")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("coinbase status %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return err
		}
		seq++
		snap, err := ParseCoinbaseL2(body, f.Pair, f.Fees, time.Now().UnixMilli(), seq)
		if err != nil {
			return err
		}
		emit(snap)
		return nil
	}

	if err := fetchOnce(); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := fetchOnce(); err != nil {
				return err
			}
		}
	}
}

// KrakenWSFeed streams real-time L2 book updates from Kraken WebSocket v2 public API.
type KrakenWSFeed struct {
	Symbol   string // e.g. "USDC/USD", "EURC/USDC"
	Pair     domain.Pair
	Fees     domain.FeeSchedule
	Depth    int    // 10, 25, 100
	Endpoint string // defaults to wss://ws.kraken.com/v2
}

// Venue implements Feed.
func (f *KrakenWSFeed) Venue() domain.VenueID { return domain.VenueKraken }

// Run connects to Kraken WS v2, subscribes to the L2 book channel, and emits snapshots.
func (f *KrakenWSFeed) Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error {
	endpoint := f.Endpoint
	if endpoint == "" {
		endpoint = "wss://ws.kraken.com/v2"
	}
	depth := f.Depth
	if depth <= 0 {
		depth = 10
	}

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ws, err := DialWS(dialCtx, endpoint)
	cancel()
	if err != nil {
		return err
	}
	defer ws.Close()

	sub := map[string]interface{}{
		"method": "subscribe",
		"params": map[string]interface{}{
			"channel": "book",
			"symbol":  []string{f.Symbol},
			"depth":   depth,
		},
	}
	payload, _ := json.Marshal(sub)
	if err := ws.WriteText(payload); err != nil {
		return err
	}

	var seq uint64
	for {
		if ctx.Err() != nil {
			return nil
		}
		msg, err := ws.ReadText(5 * time.Second)
		if err != nil {
			return err
		}
		if !bytes.Contains(msg, []byte(`"channel":"book"`)) {
			continue
		}
		seq++
		snap, err := ParseKrakenV2Book(msg, f.Pair, f.Fees, time.Now().UnixMilli(), seq)
		if err != nil {
			continue
		}
		emit(snap)
	}
}

// CurvePoolFeed periodically discretizes an Ethereum Curve StableSwap pool into synthetic L2 depth.
type CurvePoolFeed struct {
	Params       orderbook.CurvePoolParams
	PollInterval time.Duration
	// ReserveFetcher optionally refreshes (reserveBase, reserveQuote, rateScale, blockNum)
	// from an Ethereum JSON-RPC endpoint; if nil, emits static Params heartbeats.
	ReserveFetcher func(ctx context.Context) (resBase, resQuote, rate float64, seq uint64, err error)
}

// Venue implements Feed.
func (f *CurvePoolFeed) Venue() domain.VenueID {
	if f.Params.Venue != "" {
		return f.Params.Venue
	}
	return domain.VenueCurve
}

// Run refreshes Curve pool state and emits discretized synthetic L2 VenueBookSnapshots.
func (f *CurvePoolFeed) Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error {
	interval := f.PollInterval
	if interval <= 0 {
		interval = 1000 * time.Millisecond
	}
	p := f.Params
	step := func() error {
		if f.ReserveFetcher != nil {
			rb, rq, rate, seq, err := f.ReserveFetcher(ctx)
			if err != nil {
				return err
			}
			p.ReserveBase = rb
			p.ReserveQuote = rq
			if rate > 0 {
				p.RateScale = rate
			}
			p.Sequence = seq
		} else {
			p.Sequence++
		}
		p.TimestampMs = time.Now().UnixMilli()
		snap, err := orderbook.DiscretizeCurveStableSwap(p)
		if err != nil {
			return err
		}
		emit(snap)
		return nil
	}

	if err := step(); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := step(); err != nil {
				return err
			}
		}
	}
}
