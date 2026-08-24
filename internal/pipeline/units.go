package pipeline

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/media"
	"github.com/snapfix/snapfix/internal/output"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// processSingle handles one standalone memory.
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
		return ex.deliverUnprocessed(m, localMain)
	}

	target := ex.target(m)
	isVideo := kind == media.KindMP4
	subdir := ""
	if m.Confidence == match.Unmatched {
		subdir = "unmatched"
	}

	burn := ex.opts.burnOverlays() && m.Overlay != nil
	var burnedPath string
	var burnedExt string
	if burn {
		burnedPath, burnedExt, err = ex.burnSingle(ctx, m, localMain, isVideo, unitDir)
		if err != nil {
			// Burn failures should not cost the user the media: fall back to
			// the clean file with a warning.
			ex.warns.Add(report.MetadataWriteFailed, report.SevWarn, m.Main.MemberPath,
				"overlay burn-in failed (%v); delivering clean copy only", err)
			burn = false
		}
	}

	if burn {
		if err := ex.writeMeta(ctx, target, burnedPath, isVideo); err != nil {
			return err
		}
		rel := ex.org.Reserve(captureTime, m.Main.UUID, "", subdir, burnedExt)
		if _, err := output.Finalize(burnedPath, ex.opts.OutDir, rel, captureTime); err != nil {
			return err
		}
		if !ex.opts.keepClean() {
			return nil
		}
		return ex.deliverClean(ctx, m, localMain, isVideo, unitDir, "clean", subdir)
	}
	return ex.deliverClean(ctx, m, localMain, isVideo, unitDir, "", subdir)
}

// deliverClean ships the overlay-free copy, applying the compression slider
// (lossless keeps original bytes; other levels re-encode).
func (ex *executor) deliverClean(ctx context.Context, m *match.Memory, localMain string, isVideo bool, unitDir, variant, subdir string) error {
	captureTime := m.CaptureTime()
	target := ex.target(m)
	outPath := localMain
	ext := m.Main.Ext

	switch {
	case isVideo && plan.ForcesVideoReencode(ex.opts.VideoCompression):
		enc := filepath.Join(unitDir, "compressed"+variant+".mp4")
		err := ex.lanes.encode(ctx, ex.warns, m.Main.MemberPath, func(spec tools.EncodeSpec) error {
			return tools.Reencode(ctx, ex.toolPaths.FFmpeg, localMain, enc, spec)
		})
		if err != nil {
			return fmt.Errorf("compress video: %w", err)
		}
		outPath, ext = enc, "mp4"
	case !isVideo && plan.ForcesImageReencode(ex.opts.ImageCompression) && m.Main.Ext != "png":
		enc := filepath.Join(unitDir, "compressed"+variant+".jpg")
		if err := media.RecompressImage(localMain, enc, plan.JPEGQuality(ex.opts.ImageCompression)); err != nil {
			return fmt.Errorf("compress image: %w", err)
		}
		outPath, ext = enc, "jpg"
	}

	if err := ex.writeMeta(ctx, target, outPath, isVideo); err != nil {
		return err
	}
	rel := ex.org.Reserve(captureTime, m.Main.UUID, variant, subdir, ext)
	_, err := output.Finalize(outPath, ex.opts.OutDir, rel, captureTime)
	return err
}

// burnSingle composites the overlay onto one photo or video, returning the
// burned temp file and its extension.
func (ex *executor) burnSingle(ctx context.Context, m *match.Memory, localMain string, isVideo bool, unitDir string) (string, string, error) {
	localOverlay, err := ex.extract(ctx, *m.Overlay, unitDir)
	if err != nil {
		return "", "", fmt.Errorf("extract overlay: %w", err)
	}
	if isVideo {
		out := filepath.Join(unitDir, "burned.mp4")
		err := ex.lanes.encode(ctx, ex.warns, m.Main.MemberPath, func(spec tools.EncodeSpec) error {
			return tools.BurnOverlay(ctx, ex.toolPaths.FFmpeg, localMain, localOverlay, out, spec)
		})
		if err != nil {
			return "", "", err
		}
		return out, "mp4", nil
	}
	ext := "jpg"
	if m.Main.Ext == "png" {
		ext = "png"
	}
	out := filepath.Join(unitDir, "burned."+ext)
	res, err := media.CompositeImage(localMain, localOverlay, out, plan.JPEGQuality(ex.opts.ImageCompression))
	if err != nil {
		return "", "", err
	}
	if res.Resized {
		ex.warns.Add(report.OverlayDimMismatch, report.SevInfo, m.Main.MemberPath,
			"overlay dimensions differed from the photo; overlay was scaled to fit")
	}
	return out, ext, nil
}

// deliverUnprocessed ships an unreadable (suspected encrypted) file as-is.
func (ex *executor) deliverUnprocessed(m *match.Memory, localMain string) error {
	ct := m.CaptureTime()
	rel := path.Join("unprocessed", path.Base(m.Main.MemberPath))
	if _, err := output.Finalize(localMain, ex.opts.OutDir, rel, ct); err != nil {
		return err
	}
	ex.warns.Add(report.UnreadableFile, report.SevWarn, m.Main.MemberPath,
		"unreadable media (possibly My Eyes Only encrypted); copied to unprocessed/ as-is")
	ex.stats.Skipped.Add(1)
	return nil
}

// processGroup merges one multi-snap recording.
func (ex *executor) processGroup(ctx context.Context, g *group.Group) {
	if err := ex.doGroup(ctx, g); err != nil {
		if ctx.Err() != nil {
			return
		}
		ex.stats.Failed.Add(1)
		ex.warns.Add(report.MetadataWriteFailed, report.SevError, g.Memories[0].Main.MemberPath,
			"segment group: %v", err)
		return
	}
	ex.stats.Done.Add(1)
}

func (ex *executor) doGroup(ctx context.Context, g *group.Group) error {
	unitDir, err := os.MkdirTemp(ex.tempRoot, "g-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(unitDir)

	// Extract and sniff every segment; an unreadable segment demotes the
	// whole group to individual processing (a partial merge would lie).
	locals := make([]string, len(g.Memories))
	for i, m := range g.Memories {
		p, err := ex.extract(ctx, m.Main, unitDir)
		if err != nil {
			return fmt.Errorf("extract segment %d: %w", i+1, err)
		}
		kind, err := media.SniffFile(p)
		if err != nil || kind != media.KindMP4 {
			ex.warns.Add(report.SegmentGroupUncertain, report.SevWarn, m.Main.MemberPath,
				"segment unreadable or not a video; group disbanded — segments processed individually")
			for _, mm := range g.Memories {
				ex.processSingle(ctx, mm)
			}
			return nil
		}
		locals[i] = p
	}

	infos := make([]tools.StreamInfo, len(locals))
	for i, p := range locals {
		info, err := tools.Probe(ctx, ex.toolPaths.FFprobe, p)
		if err != nil {
			return fmt.Errorf("probe segment %d: %w", i+1, err)
		}
		infos[i] = info
	}
	uniform := true
	for i := 1; i < len(infos); i++ {
		if !infos[0].SameConcatParams(infos[i]) {
			uniform = false
			break
		}
	}

	anyOverlay := false
	for _, m := range g.Memories {
		if m.Overlay != nil {
			anyOverlay = true
			break
		}
	}
	burn := ex.opts.burnOverlays() && anyOverlay

	first := g.Memories[0]
	captureTime := g.CaptureTime()
	target := ex.target(first)

	// Burned output: every segment re-encoded uniformly (burn where an
	// overlay exists) so the pieces concat losslessly afterwards. One lane
	// acquisition covers the whole group — mixing GPU and CPU encoders
	// within a group would break the -c copy concat (mismatched params).
	if burn {
		burnedSegs := make([]string, len(locals))
		err := ex.lanes.encode(ctx, ex.warns, first.Main.MemberPath, func(spec tools.EncodeSpec) error {
			for i, m := range g.Memories {
				out := filepath.Join(unitDir, fmt.Sprintf("enc-%03d.mp4", i))
				if m.Overlay != nil {
					ov, err := ex.extract(ctx, *m.Overlay, unitDir)
					if err != nil {
						return fmt.Errorf("extract overlay %d: %w", i+1, err)
					}
					if err := tools.BurnOverlay(ctx, ex.toolPaths.FFmpeg, locals[i], ov, out, spec); err != nil {
						return fmt.Errorf("burn segment %d: %w", i+1, err)
					}
				} else {
					if err := tools.Reencode(ctx, ex.toolPaths.FFmpeg, locals[i], out, spec); err != nil {
						return fmt.Errorf("re-encode segment %d: %w", i+1, err)
					}
				}
				burnedSegs[i] = out
			}
			return nil
		})
		if err != nil {
			return err
		}
		joined := filepath.Join(unitDir, "joined-burned.mp4")
		if err := tools.ConcatCopy(ctx, ex.toolPaths.FFmpeg, burnedSegs, joined); err != nil {
			return fmt.Errorf("concat burned segments: %w", err)
		}
		if err := ex.writeMeta(ctx, target, joined, true); err != nil {
			return err
		}
		rel := ex.org.Reserve(captureTime, first.Main.UUID, "", "", "mp4")
		if _, err := output.Finalize(joined, ex.opts.OutDir, rel, captureTime); err != nil {
			return err
		}
		if !ex.opts.keepClean() {
			return nil
		}
	}

	// Clean output (primary when not burning; "-clean" variant otherwise).
	joined := filepath.Join(unitDir, "joined.mp4")
	switch {
	case plan.ForcesVideoReencode(ex.opts.VideoCompression):
		// Compression slider active: every segment goes through one encode
		// at the selected level (single lane hold — see burn path), then
		// joins losslessly.
		encSegs := make([]string, len(locals))
		err = ex.lanes.encode(ctx, ex.warns, first.Main.MemberPath, func(spec tools.EncodeSpec) error {
			for i, p := range locals {
				out := filepath.Join(unitDir, fmt.Sprintf("cln-%03d.mp4", i))
				if err := tools.Reencode(ctx, ex.toolPaths.FFmpeg, p, out, spec); err != nil {
					return fmt.Errorf("compress segment %d: %w", i+1, err)
				}
				encSegs[i] = out
			}
			return nil
		})
		if err == nil {
			err = tools.ConcatCopy(ctx, ex.toolPaths.FFmpeg, encSegs, joined)
		}
	case uniform:
		err = tools.ConcatCopy(ctx, ex.toolPaths.FFmpeg, locals, joined)
	default:
		ex.warns.Add(report.CodecMismatchReencode, report.SevWarn, first.Main.MemberPath,
			"segment codec parameters differ; re-encoding to join")
		err = ex.lanes.encode(ctx, ex.warns, first.Main.MemberPath, func(spec tools.EncodeSpec) error {
			return tools.ConcatReencode(ctx, ex.toolPaths.FFmpeg, locals, joined, spec)
		})
	}
	if err != nil {
		return fmt.Errorf("concat: %w", err)
	}
	if err := ex.writeMeta(ctx, target, joined, true); err != nil {
		return err
	}
	variant := ""
	if burn {
		variant = "clean"
	}
	rel := ex.org.Reserve(captureTime, first.Main.UUID, variant, "", "mp4")
	_, err = output.Finalize(joined, ex.opts.OutDir, rel, captureTime)
	return err
}
