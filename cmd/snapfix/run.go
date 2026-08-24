package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
)

func runCmd() *cobra.Command {
	var opts pipeline.Options
	var gapSec int
	var videoComp, imageComp string
	cmd := &cobra.Command{
		Use:   "run [export.zip|folder ...]",
		Short: "Process an export: restore metadata + GPS, merge multi-snaps, composite overlays",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := contextOf(cmd)
			start := time.Now()

			var err error
			if opts.VideoCompression, err = plan.ParseLevel(videoComp); err != nil {
				return err
			}
			if opts.ImageCompression, err = plan.ParseLevel(imageComp); err != nil {
				return err
			}

			res, err := ingest.Scan(ctx, args)
			if err != nil {
				return err
			}
			defer res.Close()

			var warns report.Collector
			mres := match.Match(res.History.Entries, res.Files, &warns)
			groups := group.Segments(mres.Memories, time.Duration(gapSec)*time.Second, mres.Degraded, &warns)

			fmt.Printf("Matched %d memories (%s); %d multi-snap groups detected\n",
				len(mres.Memories), mres.Summary(), len(groups))
			if mres.Degraded {
				fmt.Println("NOTE: degraded matching mode — see warnings; re-select original zips if possible")
			}

			stats, err := pipeline.Run(ctx, res, mres, groups, opts, &warns)
			if err != nil {
				return err
			}

			fmt.Printf("\nDone in %s: %d processed, %d failed, %d skipped\n",
				time.Since(start).Round(time.Second),
				stats.Done.Load(), stats.Failed.Load(), stats.Skipped.Load())
			printWarningSummary(&warns)
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.OutDir, "out", "snapfix-output", "output directory")
	cmd.Flags().StringVar(&opts.TempDir, "temp", "", "temp directory (default: OS temp)")
	cmd.Flags().StringVar(&opts.FallbackTZ, "tz", "UTC", "fallback IANA timezone for memories without GPS")
	cmd.Flags().IntVar(&opts.Workers, "workers", 0, "parallel workers (default: min(16, 2×CPU))")
	cmd.Flags().IntVar(&opts.ExifWorkers, "exif-workers", 3, "persistent exiftool processes")
	cmd.Flags().StringVar(&opts.Structure, "folders", "flat", "output folder structure: flat | yyyy | yyyy_mm")
	cmd.Flags().StringVar(&opts.Pattern, "pattern", "", "filename pattern (tokens: {yyyy}{mm}{dd}{hh}{min}{ss}{uuid8})")
	cmd.Flags().IntVar(&gapSec, "gap", 10, "multi-snap grouping gap in seconds")
	cmd.Flags().StringVar(&opts.OverlayMode, "overlays", pipeline.OverlayBurnKeepClean,
		"overlay handling: burnin_keep_clean | burnin_only | clean_only")
	cmd.Flags().BoolVar(&opts.MergeSegments, "merge-segments", true, "rejoin chopped multi-snap recordings")
	cmd.Flags().StringVar(&videoComp, "video-compression", "lossless", "video compression: lossless | low | medium | high")
	cmd.Flags().StringVar(&imageComp, "image-compression", "lossless", "image compression: lossless | low | medium | high")
	cmd.Flags().StringVar(&opts.HWAccel, "hwaccel", "auto", "GPU encoding: auto | none | nvenc | qsv | vaapi | amf | videotoolbox")
	cmd.Flags().IntVar(&opts.GPUSessions, "gpu-sessions", 0, "max concurrent GPU encodes (0 = vendor default)")
	return cmd
}

func printWarningSummary(w *report.Collector) {
	if len(w.Warnings) == 0 {
		return
	}
	bySev := w.CountBySeverity()
	fmt.Printf("Warnings: %d error, %d warn, %d info\n",
		bySev[report.SevError], bySev[report.SevWarn], bySev[report.SevInfo])
	shown := 0
	for _, warn := range w.Warnings {
		if warn.Severity == report.SevError {
			fmt.Printf("  %s\n", warn)
			shown++
			if shown >= 10 {
				fmt.Println("  ... (more errors omitted)")
				break
			}
		}
	}
}
