package feeds

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

// Feed produces VenueBookSnapshots asynchronously until ctx is canceled or it finishes.
// Returning nil signals clean finite completion (e.g. end of replay tape);
// returning a non-nil error triggers exponential backoff reconnection in IngestPipeline.
type Feed interface {
	Venue() domain.VenueID
	Run(ctx context.Context, emit func(domain.VenueBookSnapshot)) error
}

// PipelineConfig tunes conflation, reconnect backoff, and optional snapshot recording.
type PipelineConfig struct {
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	// OnSnapshot is an optional synchronous hook invoked after a snapshot updates the book
	// (used for NDJSON recording, telemetry, or downstream pricer notifications).
	OnSnapshot func(domain.VenueBookSnapshot)
}

// PipelineStats reports atomic ingestion health and backpressure counters.
type PipelineStats struct {
	Received        int64
	Applied         int64
	CoalescedDrops  int64
	OutOfOrderDrops int64
	Reconnects      int64
	Errors          int64
}

type streamKey struct {
	venue domain.VenueID
	pair  domain.Pair
}

// conflatingQueue keeps only the latest snapshot per (venue, pair) so slow consumers
// never stall WebSocket readers or accumulate stale L2 depth queues.
type conflatingQueue struct {
	mu      sync.Mutex
	latest  map[streamKey]domain.VenueBookSnapshot
	order   []streamKey
	notify  chan struct{}
	dropped atomic.Int64
}

func newConflatingQueue() *conflatingQueue {
	return &conflatingQueue{
		latest: make(map[streamKey]domain.VenueBookSnapshot),
		notify: make(chan struct{}, 1),
	}
}

func (q *conflatingQueue) push(snap domain.VenueBookSnapshot) {
	key := streamKey{venue: snap.Venue, pair: snap.Pair}
	q.mu.Lock()
	if _, exists := q.latest[key]; exists {
		q.dropped.Add(1)
	} else {
		q.order = append(q.order, key)
	}
	q.latest[key] = snap
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *conflatingQueue) drain() []domain.VenueBookSnapshot {
	q.mu.Lock()
	if len(q.order) == 0 {
		q.mu.Unlock()
		return nil
	}
	out := make([]domain.VenueBookSnapshot, 0, len(q.order))
	for _, k := range q.order {
		out = append(out, q.latest[k])
		delete(q.latest, k)
	}
	q.order = q.order[:0]
	q.mu.Unlock()
	return out
}

// IngestPipeline runs multiple venue feeds concurrently, coalesces bursty updates,
// handles exponential backoff reconnects, and feeds the BookManager.
type IngestPipeline struct {
	mgr        *orderbook.BookManager
	cfg        PipelineConfig
	queue      *conflatingQueue
	received   atomic.Int64
	applied    atomic.Int64
	oooDrops   atomic.Int64
	reconnects atomic.Int64
	errCount   atomic.Int64
}

// NewIngestPipeline constructs an async market-data ingestion pipeline.
func NewIngestPipeline(mgr *orderbook.BookManager, cfg PipelineConfig) *IngestPipeline {
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = 100 * time.Millisecond
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 5 * time.Second
	}
	return &IngestPipeline{
		mgr:   mgr,
		cfg:   cfg,
		queue: newConflatingQueue(),
	}
}

// Stats returns a point-in-time snapshot of pipeline counters.
func (p *IngestPipeline) Stats() PipelineStats {
	return PipelineStats{
		Received:        p.received.Load(),
		Applied:         p.applied.Load(),
		CoalescedDrops:  p.queue.dropped.Load(),
		OutOfOrderDrops: p.oooDrops.Load(),
		Reconnects:      p.reconnects.Load(),
		Errors:          p.errCount.Load(),
	}
}

// Run launches all feeds and the conflating book updater until all finite feeds
// complete or ctx is canceled.
func (p *IngestPipeline) Run(ctx context.Context, sources ...Feed) error {
	if len(sources) == 0 {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var consumerWG sync.WaitGroup
	consumerDone := make(chan struct{})
	consumerWG.Add(1)
	go func() {
		defer consumerWG.Done()
		p.consumeLoop(consumerDone)
	}()

	var feedWG sync.WaitGroup
	for _, src := range sources {
		f := src
		feedWG.Add(1)
		go func() {
			defer feedWG.Done()
			p.runFeedWithBackoff(runCtx, f)
		}()
	}

	feedWG.Wait()
	close(consumerDone)
	consumerWG.Wait()
	return ctx.Err()
}

func (p *IngestPipeline) runFeedWithBackoff(ctx context.Context, f Feed) {
	backoff := p.cfg.InitialBackoff
	emit := func(snap domain.VenueBookSnapshot) {
		p.received.Add(1)
		p.queue.push(snap)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		err := f.Run(ctx, emit)
		if err == nil || ctx.Err() != nil {
			return
		}
		p.errCount.Add(1)
		p.reconnects.Add(1)

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > p.cfg.MaxBackoff {
			backoff = p.cfg.MaxBackoff
		}
	}
}

func (p *IngestPipeline) consumeLoop(done <-chan struct{}) {
	applyBatch := func() {
		for _, snap := range p.queue.drain() {
			err := p.mgr.UpdateSnapshot(snap)
			if err != nil {
				if errors.Is(err, orderbook.ErrStaleSequence) {
					p.oooDrops.Add(1)
				} else {
					p.errCount.Add(1)
				}
				continue
			}
			p.applied.Add(1)
			if p.cfg.OnSnapshot != nil {
				p.cfg.OnSnapshot(snap)
			}
		}
	}

	for {
		select {
		case <-p.queue.notify:
			applyBatch()
		case <-done:
			applyBatch()
			return
		}
	}
}
