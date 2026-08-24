package pipeline

import (
	"context"

	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// encodeLanes governs video encodes across two resource pools: a GPU lane
// sized to the driver's session limit and a CPU lane sized to physical
// cores. Encodes grab whichever lane frees first (GPU preferred), and any
// hardware failure retries on CPU so GPU trouble never fails a unit.
type encodeLanes struct {
	gpu   chan struct{} // nil when no working hardware encoder
	cpu   chan struct{}
	hw    *tools.HWAccel
	level plan.Level
}

func newEncodeLanes(hw *tools.HWAccel, level plan.Level, gpuSessions, cpuSlots int) *encodeLanes {
	l := &encodeLanes{hw: hw, level: level, cpu: make(chan struct{}, cpuSlots)}
	if hw != nil {
		if gpuSessions <= 0 {
			gpuSessions = hw.DefaultSessions
		}
		l.gpu = make(chan struct{}, gpuSessions)
	}
	return l
}

func (l *encodeLanes) cpuSpec() tools.EncodeSpec { return plan.VideoEncode(l.level) }
func (l *encodeLanes) gpuSpec() tools.EncodeSpec { return plan.VideoEncodeFor(l.level, l.hw) }

// encode runs fn with an acquired encoder spec. fn may be called twice: once
// on the GPU lane and, if that fails, once more on the CPU lane (the
// fallback that turns GPU flakiness into a throughput problem instead of a
// correctness problem).
func (l *encodeLanes) encode(ctx context.Context, warns *safeCollector, subject string, fn func(spec tools.EncodeSpec) error) error {
	if l.gpu == nil {
		return l.runCPU(ctx, fn)
	}
	// Prefer an idle GPU slot; otherwise take whichever lane frees first.
	select {
	case l.gpu <- struct{}{}:
		return l.runGPUWithFallback(ctx, warns, subject, fn)
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case l.gpu <- struct{}{}:
		return l.runGPUWithFallback(ctx, warns, subject, fn)
	case l.cpu <- struct{}{}:
		defer func() { <-l.cpu }()
		return fn(l.cpuSpec())
	}
}

func (l *encodeLanes) runGPUWithFallback(ctx context.Context, warns *safeCollector, subject string, fn func(spec tools.EncodeSpec) error) error {
	err := func() error {
		defer func() { <-l.gpu }()
		return fn(l.gpuSpec())
	}()
	if err == nil || ctx.Err() != nil {
		return err
	}
	warns.Add(report.HWAccelFallback, report.SevWarn, subject,
		"hardware encode failed (%v); retried on CPU", err)
	return l.runCPU(ctx, fn)
}

func (l *encodeLanes) runCPU(ctx context.Context, fn func(spec tools.EncodeSpec) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case l.cpu <- struct{}{}:
		defer func() { <-l.cpu }()
		return fn(l.cpuSpec())
	}
}
