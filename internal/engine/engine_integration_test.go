//go:build integration

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/store"
	"github.com/snapfix/snapfix/internal/tools"
)

func requireExiftool(t *testing.T) {
	t.Helper()
	if p := tools.Detect(""); p.ExifTool == "" {
		t.Skip("exiftool not installed")
	}
}

func makeExport(t *testing.T, dir string, n int) []string {
	t.Helper()
	base := time.Date(2024, 2, 10, 8, 0, 0, 0, time.UTC)
	spec := fixture.Spec{}
	for i := 0; i < n; i++ {
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i) * time.Hour), Type: export.MediaImage,
		})
	}
	zips, err := fixture.GenerateZips(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	return zips
}

func waitForState(t *testing.T, st *store.Store, jobID int64, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		job, err := st.GetJob(jobID)
		if err != nil {
			t.Fatal(err)
		}
		switch job.State {
		case want:
			return
		case store.JobFailed:
			if want != store.JobFailed {
				t.Fatalf("job failed: %s", job.Error)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	job, _ := st.GetJob(jobID)
	t.Fatalf("timeout waiting for state %s (currently %s)", want, job.State)
}

func TestEngineLifecycle(t *testing.T) {
	requireExiftool(t)
	dir := t.TempDir()
	zips := makeExport(t, filepath.Join(dir, "export"), 6)

	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := engine.New(st)

	cfg := engine.JobConfig{
		Sources: zips,
		Options: pipeline.Options{
			OutDir: filepath.Join(dir, "out"), FallbackTZ: "UTC",
			OverlayMode: pipeline.OverlayCleanOnly, MergeSegments: true,
			HWAccel: "none",
		},
	}
	jobID, summary, err := mgr.CreateJob(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Units != 6 || summary.Memories != 6 {
		t.Fatalf("plan summary = %+v, want 6 units/memories", summary)
	}

	job, err := st.GetJob(jobID)
	if err != nil || job.State != store.JobReady {
		t.Fatalf("state = %v (%v), want ready", job.State, err)
	}

	if err := mgr.Start(jobID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, st, jobID, store.JobDone, 60*time.Second)

	counts, err := st.UnitCounts(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if counts[store.UnitDone] != 6 {
		t.Fatalf("unit counts = %v, want 6 done", counts)
	}

	var files int
	filepath.Walk(cfg.Options.OutDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			files++
		}
		return nil
	})
	if files != 6 {
		t.Fatalf("output files = %d, want 6", files)
	}
}

func TestEngineResumeSkipsDoneUnits(t *testing.T) {
	requireExiftool(t)
	dir := t.TempDir()
	zips := makeExport(t, filepath.Join(dir, "export"), 4)

	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := engine.New(st)

	cfg := engine.JobConfig{
		Sources: zips,
		Options: pipeline.Options{
			OutDir: filepath.Join(dir, "out"), FallbackTZ: "UTC",
			OverlayMode: pipeline.OverlayCleanOnly, MergeSegments: true, HWAccel: "none",
		},
	}
	jobID, _, err := mgr.CreateJob(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Start(jobID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, st, jobID, store.JobDone, 60*time.Second)

	// Record output mtimes, then simulate an interrupted re-run: job says
	// running (crash), one unit back to pending.
	outputs, err := st.DoneOutputs(jobID)
	if err != nil || len(outputs) != 4 {
		t.Fatalf("outputs = %v (%v)", outputs, err)
	}
	units, err := st.UnitsByState(jobID, store.UnitDone, 10, 0)
	if err != nil || len(units) != 4 {
		t.Fatalf("units = %v (%v)", units, err)
	}
	touched := map[string]time.Time{}
	for _, rel := range outputs {
		p := filepath.Join(cfg.Options.OutDir, filepath.FromSlash(rel))
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		touched[rel] = info.ModTime()
	}

	if err := st.MarkUnit(units[0].ID, store.UnitPending, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState(jobID, store.JobRunning, ""); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Recover(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, st, jobID, store.JobDone, 60*time.Second)

	counts, err := st.UnitCounts(jobID)
	if err != nil || counts[store.UnitDone] != 4 {
		t.Fatalf("counts after resume = %v (%v)", counts, err)
	}

	// The three untouched units' outputs must not have been rewritten.
	rewritten := 0
	for rel, mt := range touched {
		p := filepath.Join(cfg.Options.OutDir, filepath.FromSlash(rel))
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("output %s vanished after resume: %v", rel, err)
		}
		if !info.ModTime().Equal(mt) {
			rewritten++
		}
	}
	if rewritten > 1 {
		t.Errorf("%d outputs rewritten on resume, want at most the 1 re-run unit", rewritten)
	}

	// And no duplicate/extra files appeared (name collision on resume).
	var files int
	filepath.Walk(cfg.Options.OutDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			files++
		}
		return nil
	})
	if files != 4 {
		t.Errorf("output files after resume = %d, want 4", files)
	}
}

func TestEngineRefusesChangedInputs(t *testing.T) {
	requireExiftool(t)
	dir := t.TempDir()
	exportDir := filepath.Join(dir, "export")
	zips := makeExport(t, exportDir, 3)

	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := engine.New(st)

	cfg := engine.JobConfig{
		Sources: zips,
		Options: pipeline.Options{
			OutDir: filepath.Join(dir, "out"), FallbackTZ: "UTC",
			OverlayMode: pipeline.OverlayCleanOnly, MergeSegments: true, HWAccel: "none",
		},
	}
	jobID, _, err := mgr.CreateJob(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Swap the zip contents before starting.
	makeExportOverwrite(t, exportDir, 5)

	if err := mgr.Start(jobID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, st, jobID, store.JobFailed, 30*time.Second)
	job, _ := st.GetJob(jobID)
	if job.Error == "" {
		t.Error("expected an inputs-changed error message")
	}
}

func makeExportOverwrite(t *testing.T, dir string, n int) {
	t.Helper()
	base := time.Date(2025, 7, 1, 9, 0, 0, 0, time.UTC)
	spec := fixture.Spec{}
	for i := 0; i < n; i++ {
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i) * time.Hour), Type: export.MediaImage,
		})
	}
	if _, err := fixture.GenerateZips(dir, spec); err != nil {
		t.Fatal(err)
	}
}
