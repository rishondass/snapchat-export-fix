// Package pipeline executes the repair plan: extract → verify → write
// metadata → finalize, with bounded parallelism.
package pipeline

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/media"
	"github.com/snapfix/snapfix/internal/meta"
	"github.com/snapfix/snapfix/internal/output"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// Options configures one run.
type Options struct {
	OutDir      string
	TempDir     string // "" = OS temp
	FallbackTZ  string // IANA name for memories without GPS
	Workers     int    // 0 = min(16, 2×NumCPU)
	ExifWorkers int    // 0 = 3
	Structure   string // output.Structure*
	Pattern     string // filename pattern
}

func (o *Options) defaults() {
	if o.Workers <= 0 {
		o.Workers = min(16, 2*runtime.NumCPU())
	}
	if o.ExifWorkers <= 0 {
		o.ExifWorkers = 3
	}
}

// Stats counts unit outcomes.
type Stats struct {
	Done    atomic.Int64
	Failed  atomic.Int64
	Skipped atomic.Int64
}

// safeCollector makes report.Collector usable from worker goroutines.
type safeCollector struct {
	mu sync.Mutex
	c  *report.Collector
}

func (s *safeCollector) Add(code report.Code, sev report.Severity, subject, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.c.Add(code, sev, subject, format, args...)
}

// Run processes all memories. Warnings append to warns; per-unit failures
// do not abort the run.
func Run(ctx context.Context, scan *ingest.ScanResult, mres *match.Result, opts Options, warns *report.Collector) (*Stats, error) {
	opts.defaults()

	toolPaths := tools.Detect("")
	if toolPaths.ExifTool == "" {
		return nil, fmt.Errorf("exiftool not found — %s", tools.InstallHint(tools.ExifTool))
	}
	pool, err := tools.NewExifPool(toolPaths.ExifTool, opts.ExifWorkers)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	if v, err := pool.Version(ctx); err != nil {
		return nil, fmt.Errorf("exiftool health check failed: %w", err)
	} else {
		slog.Info("exiftool ready", "version", v, "workers", opts.ExifWorkers)
	}

	tz, err := meta.NewTZResolver(opts.FallbackTZ)
	if err != nil {
		return nil, err
	}
	org, err := output.NewOrganizer(opts.Structure, opts.Pattern)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	tempRoot, err := os.MkdirTemp(opts.TempDir, "snapfix-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tempRoot)

	srcByID := make(map[string]ingest.Source, len(scan.Sources))
	for _, s := range scan.Sources {
		srcByID[s.ID()] = s
	}

	sc := &safeCollector{c: warns}
	stats := &Stats{}
	ex := &executor{
		opts: opts, pool: pool, tz: tz, org: org,
		srcByID: srcByID, tempRoot: tempRoot, warns: sc, stats: stats,
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.Workers)
	total := len(mres.Memories)
	for i, m := range mres.Memories {
		m := m
		i := i
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			ex.processSingle(gctx, m)
			done := stats.Done.Load() + stats.Failed.Load() + stats.Skipped.Load()
			if done%200 == 0 || i == total-1 {
				slog.Info("progress", "done", done, "total", total)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return stats, err
	}
	return stats, nil
}

type executor struct {
	opts     Options
	pool     *tools.ExifPool
	tz       *meta.TZResolver
	org      *output.Organizer
	srcByID  map[string]ingest.Source
	tempRoot string
	warns    *safeCollector
	stats    *Stats
}

// processSingle handles one memory with no segment merging (M2 behavior;
// groups gain a dedicated path in M3).
func (ex *executor) processSingle(ctx context.Context, m *match.Memory) {
	if err := ex.doSingle(ctx, m); err != nil {
		if ctx.Err() != nil {
			return
		}
		ex.stats.Failed.Add(1)
		ex.warns.Add(report.MetadataWriteFailed, report.SevError, m.Main.MemberPath, "%v", err)
		return
	}
	ex.stats.Done.Add(1)
}

func (ex *executor) doSingle(ctx context.Context, m *match.Memory) error {
	unitDir, err := os.MkdirTemp(ex.tempRoot, "u-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(unitDir)

	localMain, err := ex.extract(ctx, m.Main, unitDir)
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}

	kind, err := media.SniffFile(localMain)
	if err != nil {
		return fmt.Errorf("sniff: %w", err)
	}
	captureTime := m.CaptureTime()
	if !media.Readable(kind) {
		// Suspected encrypted (My Eyes Only) or corrupt: deliver untouched
		// for the user to inspect, under unprocessed/.
		rel := path.Join("unprocessed", path.Base(m.Main.MemberPath))
		if _, err := output.Finalize(localMain, ex.opts.OutDir, rel, captureTime); err != nil {
			return err
		}
		ex.warns.Add(report.UnreadableFile, report.SevWarn, m.Main.MemberPath,
			"unreadable media (possibly My Eyes Only encrypted); copied to unprocessed/ as-is")
		ex.stats.Skipped.Add(1)
		return nil
	}

	target := ex.target(m)
	var args []string
	if kind == media.KindMP4 {
		args = meta.VideoArgs(target, localMain)
	} else {
		args = meta.ImageArgs(target, localMain)
	}
	if _, err := ex.pool.Run(ctx, args...); err != nil {
		return fmt.Errorf("write metadata: %w", err)
	}

	subdir := ""
	if m.Confidence == match.Unmatched {
		subdir = "unmatched"
	}
	rel := ex.org.Reserve(captureTime, m.Main.UUID, "", subdir, m.Main.Ext)
	if _, err := output.Finalize(localMain, ex.opts.OutDir, rel, captureTime); err != nil {
		return err
	}
	return nil
}

// target builds the metadata plan for a memory.
func (ex *executor) target(m *match.Memory) meta.Target {
	lat, lon, hasGPS := m.GPS()
	loc, usedFallback := ex.tz.Resolve(lat, lon, hasGPS)
	if hasGPS && usedFallback {
		ex.warns.Add(report.TZFallbackUsed, report.SevInfo, m.Main.MemberPath,
			"GPS present but timezone lookup failed; using fallback timezone")
	}
	return meta.Target{
		CaptureUTC: m.CaptureTime(),
		DateOnly:   m.DateOnly(),
		Lat:        lat,
		Lon:        lon,
		HasGPS:     hasGPS,
		Local:      loc,
	}
}

// extract copies one member into the unit temp dir.
func (ex *executor) extract(ctx context.Context, f ingest.MediaFile, unitDir string) (string, error) {
	src, ok := ex.srcByID[f.SourceID]
	if !ok {
		return "", fmt.Errorf("unknown source %s", f.SourceID)
	}
	rc, err := src.OpenMember(ctx, f.MemberPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	dst := filepath.Join(unitDir, path.Base(f.MemberPath))
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return dst, nil
}
