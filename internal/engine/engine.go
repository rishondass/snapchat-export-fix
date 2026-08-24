// Package engine drives store-backed jobs through the pipeline: planning,
// execution with per-unit state transitions, pause/cancel/retry, and
// crash-safe resume.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/store"
)

// JobConfig is what a job persists: its inputs and options.
type JobConfig struct {
	Sources []string         `json:"sources"`
	Options pipeline.Options `json:"options"`
}

// PlanSummary is the scan report stored on the job and shown pre-run.
type PlanSummary struct {
	Entries      int    `json:"entries"`
	Files        int    `json:"files"`
	Memories     int    `json:"memories"`
	MatchSummary string `json:"matchSummary"`
	Degraded     bool   `json:"degraded"`
	Groups       int    `json:"segmentGroups"`
	Units        int    `json:"units"`
	InputBytes   int64  `json:"inputBytes"`
}

// Manager owns job execution: one job runs at a time, others queue.
type Manager struct {
	st     *store.Store
	Events *Broker

	mu      sync.Mutex
	current *running
	queue   []int64
}

type running struct {
	jobID  int64
	cancel context.CancelFunc
	// pausing marks the stop as pause (state paused) vs cancel.
	pausing bool
	done    chan struct{}
}

// New creates a Manager.
func New(st *store.Store) *Manager {
	return &Manager{st: st, Events: NewBroker()}
}

// Recover is called at startup: any job left running by a crash gets its
// running units reset and is resumed automatically.
func (m *Manager) Recover() error {
	ids, err := m.st.JobsInState(store.JobRunning)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := m.st.ResetRunning(id); err != nil {
			return err
		}
		// The crashed run left the row in state running; park it in paused
		// so Start's state gate accepts the resume.
		if err := m.st.SetJobState(id, store.JobPaused, ""); err != nil {
			return err
		}
		slog.Info("recovering interrupted job", "job", id)
		if err := m.Start(id); err != nil {
			slog.Warn("recovery start failed", "job", id, "err", err)
		}
	}
	return nil
}

// CreateJob validates sources, runs the fast planning pass (scan → match →
// group → units), persists everything, and leaves the job in state ready.
func (m *Manager) CreateJob(ctx context.Context, cfg JobConfig) (int64, *PlanSummary, error) {
	id, err := m.st.CreateJob(cfg)
	if err != nil {
		return 0, nil, err
	}
	if err := m.st.SetJobState(id, store.JobPlanning, ""); err != nil {
		return id, nil, err
	}

	summary, err := m.plan(ctx, id, cfg)
	if err != nil {
		_ = m.st.SetJobState(id, store.JobFailed, err.Error())
		return id, nil, err
	}
	if err := m.st.SetJobState(id, store.JobReady, ""); err != nil {
		return id, nil, err
	}
	return id, summary, nil
}

// plan opens the sources and persists fingerprints, units, and the report.
func (m *Manager) plan(ctx context.Context, jobID int64, cfg JobConfig) (*PlanSummary, error) {
	scan, err := ingest.Scan(ctx, cfg.Sources)
	if err != nil {
		return nil, err
	}
	defer scan.Close()

	paths := make([]string, 0, len(scan.Sources))
	prints := make([]string, 0, len(scan.Sources))
	for _, s := range scan.Sources {
		fp, err := s.Fingerprint()
		if err != nil {
			return nil, fmt.Errorf("fingerprint %s: %w", s.ID(), err)
		}
		paths = append(paths, s.ID())
		prints = append(prints, fp)
	}
	if err := m.st.SetSources(jobID, paths, prints); err != nil {
		return nil, err
	}

	var warns report.Collector
	mres := match.Match(scan.History.Entries, scan.Files, &warns)
	groups := group.Segments(mres.Memories, gapOf(cfg), mres.Degraded, &warns)
	if !cfg.Options.MergeSegments {
		groups = nil
	}
	units := pipeline.BuildUnits(mres, groups, cfg.Options.MergeSegments)

	storeUnits := make([]store.Unit, len(units))
	var inputBytes int64
	for i, u := range units {
		storeUnits[i] = store.Unit{Key: u.Key, Kind: u.Kind, Subject: u.Subject}
		inputBytes += u.Bytes
	}
	if _, err := m.st.SyncUnits(jobID, storeUnits); err != nil {
		return nil, err
	}
	// Planning warnings are job-level context (match quality etc.).
	for _, w := range warns.Warnings {
		_ = m.st.AddWarning(jobID, 0, w)
	}

	summary := &PlanSummary{
		Entries:      len(scan.History.Entries),
		Files:        len(scan.Files),
		Memories:     len(mres.Memories),
		MatchSummary: mres.Summary(),
		Degraded:     mres.Degraded,
		Groups:       len(groups),
		Units:        len(units),
		InputBytes:   inputBytes,
	}
	return summary, m.st.SetJobPlan(jobID, summary)
}

func gapOf(cfg JobConfig) time.Duration {
	if cfg.Options.GapSeconds > 0 {
		return time.Duration(cfg.Options.GapSeconds) * time.Second
	}
	return group.DefaultGap
}

// Start begins (or queues) execution of a planned job.
func (m *Manager) Start(jobID int64) error {
	job, err := m.st.GetJob(jobID)
	if err != nil {
		return err
	}
	switch job.State {
	case store.JobReady, store.JobPaused, store.JobFailed, store.JobCancelled:
	default:
		return fmt.Errorf("job %d is %s; cannot start", jobID, job.State)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != nil {
		for _, q := range m.queue {
			if q == jobID {
				return nil
			}
		}
		m.queue = append(m.queue, jobID)
		m.Events.Publish("state", jobID, map[string]string{"state": "queued"})
		return nil
	}
	return m.launchLocked(jobID)
}

func (m *Manager) launchLocked(jobID int64) error {
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{jobID: jobID, cancel: cancel, done: make(chan struct{})}
	m.current = r
	if err := m.st.SetJobState(jobID, store.JobRunning, ""); err != nil {
		m.current = nil
		cancel()
		return err
	}
	m.Events.Publish("state", jobID, map[string]string{"state": store.JobRunning})
	go m.execute(ctx, r)
	return nil
}

// Pause stops the running job, returning its units to pending.
func (m *Manager) Pause(jobID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil || m.current.jobID != jobID {
		return fmt.Errorf("job %d is not running", jobID)
	}
	m.current.pausing = true
	m.current.cancel()
	return nil
}

// Cancel stops the running job (or removes it from the queue) and marks it
// cancelled.
func (m *Manager) Cancel(jobID int64) error {
	m.mu.Lock()
	if m.current != nil && m.current.jobID == jobID {
		m.current.pausing = false
		m.current.cancel()
		m.mu.Unlock()
		return nil
	}
	for i, q := range m.queue {
		if q == jobID {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	return m.st.SetJobState(jobID, store.JobCancelled, "")
}

// RetryFailed re-queues a job's failed units and starts it.
func (m *Manager) RetryFailed(jobID int64) error {
	n, err := m.st.RetryFailed(jobID)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("job %d has no failed units", jobID)
	}
	return m.Start(jobID)
}

// Running reports the currently executing job id (0 = idle).
func (m *Manager) Running() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil {
		return 0
	}
	return m.current.jobID
}

// execute runs one job to completion, honoring pause/cancel.
func (m *Manager) execute(ctx context.Context, r *running) {
	jobID := r.jobID
	err := m.executeInner(ctx, jobID)

	m.mu.Lock()
	pausing := r.pausing
	m.current = nil
	var next int64
	if len(m.queue) > 0 {
		next, m.queue = m.queue[0], m.queue[1:]
	}
	m.mu.Unlock()
	close(r.done)

	switch {
	case err == nil:
		_ = m.st.SetJobState(jobID, store.JobDone, "")
		m.Events.Publish("done", jobID, nil)
	case ctx.Err() != nil:
		_ = m.st.ResetRunning(jobID)
		state := store.JobCancelled
		if pausing {
			state = store.JobPaused
		}
		_ = m.st.SetJobState(jobID, state, "")
		m.Events.Publish("state", jobID, map[string]string{"state": state})
	default:
		_ = m.st.SetJobState(jobID, store.JobFailed, err.Error())
		m.Events.Publish("state", jobID, map[string]string{"state": store.JobFailed, "error": err.Error()})
	}

	if next != 0 {
		m.mu.Lock()
		if m.current == nil {
			_ = m.launchLocked(next)
		} else {
			m.queue = append([]int64{next}, m.queue...)
		}
		m.mu.Unlock()
	}
}

func (m *Manager) executeInner(ctx context.Context, jobID int64) error {
	job, err := m.st.GetJob(jobID)
	if err != nil {
		return err
	}
	var cfg JobConfig
	if err := json.Unmarshal(job.Config, &cfg); err != nil {
		return fmt.Errorf("job config: %w", err)
	}

	scan, err := ingest.Scan(ctx, cfg.Sources)
	if err != nil {
		return err
	}
	defer scan.Close()

	// Refuse to resume when inputs changed under us: unit keys and matching
	// would silently disagree with stored state.
	storedPaths, storedPrints, err := m.st.Sources(jobID)
	if err != nil {
		return err
	}
	prints := make(map[string]string, len(storedPaths))
	for i := range storedPaths {
		prints[storedPaths[i]] = storedPrints[i]
	}
	for _, s := range scan.Sources {
		fp, err := s.Fingerprint()
		if err != nil {
			return err
		}
		if want, ok := prints[s.ID()]; ok && want != fp {
			return fmt.Errorf("source %s changed since the job was planned; create a new job", s.ID())
		}
	}

	sink := &storeSink{st: m.st, jobID: jobID, events: m.Events}
	var warns report.Collector // planning warnings were stored at plan time
	mres := match.Match(scan.History.Entries, scan.Files, &warns)
	groups := group.Segments(mres.Memories, gapOf(cfg), mres.Degraded, &warns)
	if !cfg.Options.MergeSegments {
		groups = nil
	}
	units := pipeline.BuildUnits(mres, groups, cfg.Options.MergeSegments)

	storeUnits := make([]store.Unit, len(units))
	for i, u := range units {
		storeUnits[i] = store.Unit{Key: u.Key, Kind: u.Kind, Subject: u.Subject}
	}
	stored, err := m.st.SyncUnits(jobID, storeUnits)
	if err != nil {
		return err
	}

	sess, err := pipeline.NewSession(ctx, scan, mres, groups, cfg.Options, sink)
	if err != nil {
		return err
	}
	defer sess.Close()

	doneOutputs, err := m.st.DoneOutputs(jobID)
	if err != nil {
		return err
	}
	sess.SeedUsedOutputs(doneOutputs)

	// Progress heartbeat once per second.
	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				if counts, err := m.st.UnitCounts(jobID); err == nil {
					m.Events.Publish("progress", jobID, counts)
				}
			}
		}
	}()

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sess.Workers())
	for _, u := range units {
		su, ok := stored[u.Key]
		if !ok || su.State != store.UnitPending {
			continue
		}
		u := u
		unitID := su.ID
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			_ = m.st.MarkUnit(unitID, store.UnitRunning, "", nil)
			outputs, skipped, err := sess.Process(gctx, u)
			switch {
			case gctx.Err() != nil:
				// Pause/cancel: leave as running; ResetRunning restores it.
				return nil
			case err != nil:
				_ = m.st.MarkUnit(unitID, store.UnitFailed, err.Error(), outputs)
				sink.Add(report.MetadataWriteFailed, report.SevError, u.Subject, "%v", err)
				m.Events.Publish("unit", jobID, map[string]any{"id": unitID, "state": store.UnitFailed, "subject": u.Subject})
			case skipped:
				_ = m.st.MarkUnit(unitID, store.UnitSkipped, "", outputs)
				m.Events.Publish("unit", jobID, map[string]any{"id": unitID, "state": store.UnitSkipped, "subject": u.Subject})
			default:
				_ = m.st.MarkUnit(unitID, store.UnitDone, "", outputs)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if counts, err := m.st.UnitCounts(jobID); err == nil {
		m.Events.Publish("progress", jobID, counts)
	}
	return nil
}

// storeSink persists pipeline warnings and mirrors them onto the SSE bus.
type storeSink struct {
	st     *store.Store
	jobID  int64
	events *Broker
}

func (s *storeSink) Add(code report.Code, sev report.Severity, subject, format string, args ...any) {
	w := report.Warning{Code: code, Severity: sev, Subject: subject, Message: fmt.Sprintf(format, args...)}
	_ = s.st.AddWarning(s.jobID, 0, w)
	s.events.Publish("warning", s.jobID, w)
}
