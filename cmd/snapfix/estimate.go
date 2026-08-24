package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

func estimateCmd() *cobra.Command {
	var videoComp, imageComp string
	cmd := &cobra.Command{
		Use:   "estimate [export.zip|folder ...]",
		Short: "Measure projected output size for a compression setting by sampling your own media",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := contextOf(cmd)
			vl, err := plan.ParseLevel(videoComp)
			if err != nil {
				return err
			}
			il, err := plan.ParseLevel(imageComp)
			if err != nil {
				return err
			}

			res, err := ingest.Scan(ctx, args)
			if err != nil {
				return err
			}
			defer res.Close()
			var warns report.Collector
			mres := match.Match(res.History.Entries, res.Files, &warns)

			toolPaths := tools.Detect("")
			start := time.Now()
			est, err := plan.RunEstimate(ctx, res, mres, vl, il, toolPaths, plan.EstimateOptions{})
			if err != nil {
				return err
			}

			in := est.InputVideoBytes + est.InputImageBytes
			saved := in - est.ProjectedBytes
			fmt.Printf("Compression:      video=%s image=%s\n", vl, il)
			fmt.Printf("Input:            %s (video %s, images %s)\n", human(in), human(est.InputVideoBytes), human(est.InputImageBytes))
			fmt.Printf("Projected output: %s (±%.1f%%)\n", human(est.ProjectedBytes), est.ErrorMarginPct)
			if saved > 0 {
				fmt.Printf("Estimated saving: %s (−%.1f%%)\n", human(saved), 100*float64(saved)/float64(in))
			}
			fmt.Printf("Samples:          %d video, %d image (measured in %s)\n",
				est.VideoSamples, est.ImageSamples, time.Since(start).Round(time.Second))
			if est.EstimatedEncode > 0 {
				fmt.Printf("Estimated encode time (this machine, CPU): %s\n", est.EstimatedEncode.Round(time.Minute))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&videoComp, "video-compression", "medium", "video compression: lossless | low | medium | high")
	cmd.Flags().StringVar(&imageComp, "image-compression", "medium", "image compression: lossless | low | medium | high")
	return cmd
}

func human(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
