// snapfix repairs Snapchat "Download My Data" Memories exports: restores
// EXIF/QuickTime capture dates and GPS, rejoins chopped Multi-Snap
// recordings, and composites text overlays.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

var version = "dev"

func main() {
	root := &cobra.Command{
		Use:           "snapfix",
		Short:         "Repair Snapchat Memories exports: metadata, GPS, multi-snap merging, overlays",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		// Double-clicking the binary (or bare `snapfix`) starts the web UI.
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe("", false)
		},
	}
	root.AddCommand(serveCmd())
	root.AddCommand(scanCmd())
	root.AddCommand(runCmd())
	root.AddCommand(estimateCmd())
	root.AddCommand(toolsCmd())
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func scanCmd() *cobra.Command {
	var (
		jsonOut string
		gapSec  int
		demo    bool
	)
	cmd := &cobra.Command{
		Use:   "scan [export.zip|folder ...]",
		Short: "Read-only analysis: match JSON entries to media, detect multi-snap groups, report warnings",
		RunE: func(cmd *cobra.Command, args []string) error {
			if demo {
				return runDemo()
			}
			if len(args) == 0 {
				return fmt.Errorf("provide at least one export zip or extracted folder (or --demo)")
			}
			return runScan(cmd, args, time.Duration(gapSec)*time.Second, jsonOut)
		},
	}
	cmd.Flags().StringVar(&jsonOut, "json", "", "write the full scan report to this JSON file")
	cmd.Flags().IntVar(&gapSec, "gap", 10, "multi-snap grouping gap in seconds")
	cmd.Flags().BoolVar(&demo, "demo", false, "generate a synthetic demo export in ./demo-export and scan it")
	return cmd
}

func runDemo() error {
	dir := "demo-export"
	spec := fixture.Spec{SplitZips: 2}
	// With ffmpeg on hand the demo gets real playable clips, so the full
	// pipeline (probe, concat, burn-in) exercises end to end.
	if clip, err := makeDemoClip(); err == nil {
		spec.VideoBytes = clip
	}
	base := time.Date(2025, 6, 14, 15, 4, 5, 0, time.UTC)
	spec.Items = append(spec.Items,
		fixture.Item{Time: base, Type: export.MediaImage, Lat: 40.7128, Lon: -74.0060, HasGPS: true, Overlay: true},
		fixture.Item{Time: base.Add(90 * time.Minute), Type: export.MediaImage},
	)
	spec.MultiSnap(base.Add(24*time.Hour), 4, 10*time.Second, 34.0522, -118.2437)
	spec.Items = append(spec.Items,
		fixture.Item{Time: base.Add(48 * time.Hour), Type: export.MediaVideo, Overlay: true, Lat: 51.5072, Lon: -0.1276, HasGPS: true},
	)
	paths, err := fixture.GenerateZips(dir, spec)
	if err != nil {
		return err
	}
	fmt.Printf("demo export written: %v\n\n", paths)
	return runScan(nil, paths, group.DefaultGap, "")
}

// makeDemoClip encodes a half-second test video when ffmpeg is available.
func makeDemoClip() ([]byte, error) {
	ffmpeg := tools.Find(tools.FFmpeg, config.Load().ToolsDir())
	if ffmpeg == "" {
		return nil, fmt.Errorf("ffmpeg not found")
	}
	tmp, err := os.CreateTemp("", "snapfix-demo-*.mp4")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	cmd := exec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=0.5:size=320x240:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", tmpPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%v: %s", err, out)
	}
	return os.ReadFile(tmpPath)
}

type scanReport struct {
	Sources     []string         `json:"sources"`
	Entries     int              `json:"entries"`
	Files       int              `json:"files"`
	Memories    int              `json:"memories"`
	Summary     string           `json:"summary"`
	Degraded    bool             `json:"degraded"`
	Calibration string           `json:"calibrationOffset"`
	Groups      []groupReport    `json:"segmentGroups"`
	Warnings    []report.Warning `json:"warnings"`
}

type groupReport struct {
	ID        int      `json:"id"`
	Segments  []string `json:"segments"`
	Start     string   `json:"start"`
	Uncertain bool     `json:"uncertain"`
}

func runScan(cmd *cobra.Command, paths []string, gap time.Duration, jsonOut string) error {
	ctx := contextOf(cmd)
	res, err := ingest.Scan(ctx, paths)
	if err != nil {
		return err
	}
	defer res.Close()

	var warns report.Collector
	mres := match.Match(res.History.Entries, res.Files, &warns)
	groups := group.Segments(mres.Memories, gap, mres.Degraded, &warns)

	rep := scanReport{
		Entries:     len(res.History.Entries),
		Files:       len(res.Files),
		Memories:    len(mres.Memories),
		Summary:     mres.Summary(),
		Degraded:    mres.Degraded,
		Calibration: mres.CalibrationOffset.String(),
		Warnings:    warns.Warnings,
	}
	for _, s := range res.Sources {
		rep.Sources = append(rep.Sources, s.ID())
	}
	for _, g := range groups {
		gr := groupReport{ID: g.ID, Start: g.CaptureTime().Format(time.RFC3339), Uncertain: g.Uncertain}
		for _, m := range g.Memories {
			gr.Segments = append(gr.Segments, filepath.Base(m.Main.MemberPath))
		}
		rep.Groups = append(rep.Groups, gr)
	}

	fmt.Printf("Sources:        %d\n", len(rep.Sources))
	fmt.Printf("JSON entries:   %d\n", rep.Entries)
	fmt.Printf("Media files:    %d (memories: %d)\n", rep.Files, rep.Memories)
	fmt.Printf("Match summary:  %s\n", rep.Summary)
	fmt.Printf("Degraded mode:  %v   Calibration offset: %s\n", rep.Degraded, rep.Calibration)
	fmt.Printf("Multi-snap groups: %d\n", len(rep.Groups))
	for _, g := range rep.Groups {
		marker := ""
		if g.Uncertain {
			marker = "  (uncertain)"
		}
		fmt.Printf("  #%d %s — %d segments%s\n", g.ID, g.Start, len(g.Segments), marker)
	}
	if len(rep.Warnings) > 0 {
		fmt.Printf("Warnings (%d):\n", len(rep.Warnings))
		max := len(rep.Warnings)
		if max > 25 {
			max = 25
		}
		for _, w := range rep.Warnings[:max] {
			fmt.Printf("  %s\n", w)
		}
		if len(rep.Warnings) > max {
			fmt.Printf("  ... and %d more (use --json for the full list)\n", len(rep.Warnings)-max)
		}
	}

	if jsonOut != "" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(jsonOut, data, 0o644); err != nil {
			return err
		}
		fmt.Printf("report written to %s\n", jsonOut)
	}
	return nil
}

func contextOf(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}
