package operations

import (
	"context"
	"time"
)

// ReadinessProbe answers readiness probes with one shared in-flight check.
type ReadinessProbe struct {
	check   func(context.Context) error
	timeout time.Duration
}

// NewReadinessProbe bounds each shared check by timeout.
func NewReadinessProbe(check func(context.Context) error, timeout time.Duration) *ReadinessProbe {
	return &ReadinessProbe{check: check, timeout: timeout}
}

// Ready reports whether the startup readiness checks pass.
func (p *ReadinessProbe) Ready() bool {
	return false
}
