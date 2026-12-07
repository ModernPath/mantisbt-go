package operations

import (
	"context"
	"sync"
	"time"
)

// ReadinessProbe answers readiness probes with one shared in-flight check, so
// concurrent probes hold at most one database connection.
// SR-355-0 c:49b23ba7
type ReadinessProbe struct {
	check   func(context.Context) error
	timeout time.Duration
	mu      sync.Mutex
	flight  *readinessFlight
}

type readinessFlight struct {
	done  chan struct{}
	ready bool
}

// NewReadinessProbe bounds each shared check by timeout.
func NewReadinessProbe(check func(context.Context) error, timeout time.Duration) *ReadinessProbe {
	return &ReadinessProbe{check: check, timeout: timeout}
}

// Ready reports whether the startup readiness checks pass within the timeout.
// A probe that arrives while a check is in flight receives that check's result.
func (p *ReadinessProbe) Ready() bool {
	p.mu.Lock()
	flight := p.flight
	if flight == nil {
		flight = &readinessFlight{done: make(chan struct{})}
		p.flight = flight
		// The check runs on its own context, not a probe's request context, so a
		// probe whose client goes away cannot cancel the shared check.
		go p.run(flight)
	}
	p.mu.Unlock()
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	select {
	case <-flight.done:
		return flight.ready
	case <-timer.C:
		return false
	}
}

func (p *ReadinessProbe) run(flight *readinessFlight) {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	err := p.check(ctx)
	flight.ready = err == nil && ctx.Err() == nil
	cancel()
	p.mu.Lock()
	p.flight = nil
	p.mu.Unlock()
	close(flight.done)
}
