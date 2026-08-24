// Package pipeline executes the repair plan: extract → verify → merge
// segments → composite overlays → write metadata → finalize, with bounded
// parallelism.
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

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/meta"
	"github.com/snapfix/snapfix/internal/output"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// Overlay handling modes (chosen by the user at import).
const (
	OverlayBurnKeepClean = "burnin_keep_clean"
	OverlayBurnOnly      = "burnin_only"
	OverlayCleanOnly     = "clean_only"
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

	OverlayMode   string // Overlay* constants; default burnin_keep_clean
	MergeSegments bool

	// Compression sliders (plan.Lossless when unset).
	VideoCompression plan.Level
	ImageCompression plan.Level

	// HWAccel: "auto" (default) probes for a working GPU encoder, "none"
	// forces CPU, or a vendor name (nvenc|qsv|vaapi|amf|videotoolbox).
	HWAccel string
	// GPUSessions bounds concurrent GPU encodes; 0 = vendor default.
	GPUSessions int
	// EncodeCPUSlots bounds concurrent CPU encodes; 0 = max(1, NumCPU/2).
	EncodeCPUSlots int
}

func (o *Options) defaults() {
	if o.Workers <= 0 {
		o.Workers = min(16, 2*runtime.NumCPU())
	}
	if o.ExifWorkers <= 0 {
		o.ExifWorkers = 3
	}
	if o.OverlayMode == "" {
		o.OverlayMode = OverlayBurnKeepClean
	}
	if o.VideoCompression == "" {
		o.VideoCompression = plan.Lossless
	}
	if o.ImageCompression == "" {
		o.ImageCompression = plan.Lossless
	}
	if o.HWAccel == "" {
		o.HWAccel = "auto"
	}
	if o.EncodeCPUSlots <= 0 {
		o.EncodeCPUSlots = max(1, runtime.NumCPU()/2)
	}
}

func (o *Options) burnOverlays() bool { return o.OverlayMode != OverlayCleanOnly }
func (o *Options) keepClean() bool    { return o.OverlayMode != OverlayBurnOnly }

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

// Run processes all memories and segment groups. Warnings append to warns;
// per-unit failures do not abort the run.
func Run(ctx context.Context, scan *ingest.ScanResult, mres *match.Result, groups []*group.Group, opts Options, warns *report.Collector) (*Stats, error) {
	opts.defaults()
	switch opts.OverlayMode {
	case OverlayBurnKeepClean, OverlayBurnOnly, OverlayCleanOnly:
	default:
		return nil, fmt.Errorf("unknown overlay mode %q", opts.OverlayMode)
	}

	toolPaths := tools.Detect("")
	if toolPaths.ExifTool == "" {
		return nil, fmt.Errorf("exiftool not found — %s", tools.InstallHint(tools.ExifTool))
	}
	needsFFmpeg := false
	if opts.MergeSegments && len(groups) > 0 {
		needsFFmpeg = true
	}
	for _, m := range mres.Memories {
		if m.IsVideo() && (plan.ForcesVideoReencode(opts.VideoCompression) ||
			(opts.burnOverlays() && m.Overlay != nil)) {
			needsFFmpeg = true
			break
		}
	}
	if needsFFmpeg && (toolPaths.FFmpeg == "" || toolPaths.FFprobe == "") {
		return nil, fmt.Errorf("ffmpeg/ffprobe required for segment merging and video overlays — %s", tools.InstallHint(tools.FFmpeg))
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

	var hw *tools.HWAccel
	if needsFFmpeg && opts.HWAccel != "none" {
		prefer := tools.HWVendor("")
		if opts.HWAccel != "auto" {
			prefer = tools.HWVendor(opts.HWAccel)
		}
		hw = tools.ProbeHWAccel(ctx, toolPaths.FFmpeg, prefer)
		if hw == nil {
			if prefer != "" {
				warns.Add(report.HWAccelFallback, report.SevWarn, string(prefer),
					"requested hardware encoder unavailable; using CPU")
			}
			slog.Info("encoding on CPU (no working hardware encoder)")
		}
	}

	stats := &Stats{}
	ex := &executor{
		opts: opts, toolPaths: toolPaths, pool: pool, tz: tz, org: org,
		srcByID: srcByID, tempRoot: tempRoot,
		warns: &safeCollector{c: warns}, stats: stats,
		lanes: newEncodeLanes(hw, opts.VideoCompression, opts.GPUSessions, opts.EncodeCPUSlots),
	}

	// Group members are processed inside their group unit, not as singles.
	grouped := make(map[*match.Memory]bool)
	var groupUnits []*group.Group
	if opts.MergeSegments {
		for _, g := range groups {
			groupUnits = append(groupUnits, g)
			for _, m := range g.Memories {
				grouped[m] = true
			}
		}
	}

	totalUnits := len(mres.Memories) - len(grouped) + len(groupUnits)
	var progressCount atomic.Int64
	tick := func() {
		n := progressCount.Add(1)
		if n%200 == 0 || n == int64(totalUnits) {
			slog.Info("progress", "done", n, "total", totalUnits)
		}
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.Workers)
	for _, m := range mres.Memories {
		if grouped[m] {
			continue
		}
		m := m
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			ex.processSingle(gctx, m)
			tick()
			return nil
		})
	}
	for _, gu := range groupUnits {
		gu := gu
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			ex.processGroup(gctx, gu)
			tick()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return stats, err
	}
	return stats, nil
}

type executor struct {
	opts      Options
	toolPaths tools.Paths
	pool      *tools.ExifPool
	tz        *meta.TZResolver
	org       *output.Organizer
	srcByID   map[string]ingest.Source
	tempRoot  string
	warns     *safeCollector
	stats     *Stats
	lanes     *encodeLanes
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

// writeMeta runs the exiftool write for one file.
func (ex *executor) writeMeta(ctx context.Context, t meta.Target, localPath string, isVideo bool) error {
	var args []string
	if isVideo {
		args = meta.VideoArgs(t, localPath)
	} else {
		args = meta.ImageArgs(t, localPath)
	}
	if _, err := ex.pool.Run(ctx, args...); err != nil {
		return fmt.Errorf("write metadata: %w", err)
	}
	return nil
}
