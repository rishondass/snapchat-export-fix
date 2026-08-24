package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/media"
	"github.com/snapfix/snapfix/internal/output"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// Unit kinds.
const (
	UnitSingle = "single"
	UnitGroup  = "group"
)

// Unit is one independently processable work item: a standalone memory or a
// whole multi-snap segment group.
type Unit struct {
	// Key is deterministic and content-derived, so a resumed job's units
	// line up with previously stored states.
	Key     string
	Kind    string
	Subject string
	Bytes   int64 // total input size (temp budgeting / progress)

	mem *match.Memory
	grp *group.Group
}

// BuildUnits converts match+group results into the unit list. Group members
// are absorbed into their group's unit when merging is on.
func BuildUnits(mres *match.Result, groups []*group.Group, mergeSegments bool) []Unit {
	grouped := make(map[*match.Memory]bool)
	var units []Unit
	if mergeSegments {
		for _, g := range groups {
			var members []string
			var bytes int64
			for _, m := range g.Memories {
				grouped[m] = true
				members = append(members, m.Main.MemberPath)
				bytes += m.Main.Size
				if m.Overlay != nil {
					bytes += m.Overlay.Size
				}
			}
			units = append(units, Unit{
				Key:     unitKey(UnitGroup, members),
				Kind:    UnitGroup,
				Subject: g.Memories[0].Main.MemberPath,
				Bytes:   bytes,
				grp:     g,
			})
		}
	}
	for _, m := range mres.Memories {
		if grouped[m] {
			continue
		}
		bytes := m.Main.Size
		if m.Overlay != nil {
			bytes += m.Overlay.Size
		}
		units = append(units, Unit{
			Key:     unitKey(UnitSingle, []string{m.Main.MemberPath}),
			Kind:    UnitSingle,
			Subject: m.Main.MemberPath,
			Bytes:   bytes,
			mem:     m,
		})
	}
	return units
}

func unitKey(kind string, members []string) string {
	sorted := append([]string{}, members...)
	sort.Strings(sorted)
	h := sha256.New()
	h.Write([]byte(kind))
	for _, m := range sorted {
		h.Write([]byte{0})
		h.Write([]byte(m))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// unitOut accumulates one unit's results.
type unitOut struct {
	outputs []string // relative output paths
	skipped bool     // delivered unprocessed (unreadable input)
}

// finalizeTo moves tempPath under OutDir at rel and records the output.
func (ex *executor) finalizeTo(res *unitOut, tempPath, rel string, m *match.Memory) error {
	if _, err := output.Finalize(tempPath, ex.opts.OutDir, rel, m.CaptureTime()); err != nil {
		return err
	}
	res.outputs = append(res.outputs, rel)
	return nil
}

// ProcessUnit runs one unit to completion and reports its outputs.
func (ex *executor) ProcessUnit(ctx context.Context, u Unit) (outputs []string, skipped bool, err error) {
	release, err := ex.acquireTemp(ctx, u)
	if err != nil {
		return nil, false, err
	}
	defer release()

	res := &unitOut{}
	switch u.Kind {
	case UnitGroup:
		err = ex.doGroup(ctx, u.grp, res)
	default:
		err = ex.doSingle(ctx, u.mem, res)
	}
	return res.outputs, res.skipped, err
}

func (ex *executor) doSingle(ctx context.Context, m *match.Memory, res *unitOut) error {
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
		return ex.deliverUnprocessed(m, localMain, res)
	}

	target := ex.target(m)
	isVideo := kind == media.KindMP4
	subdir := ""
	if m.Confidence == match.Unmatched {
		subdir = "unmatched"
	}

	burn := ex.opts.burnOverlays() && m.Overlay != nil
	var burnedPath, burnedExt string
	if burn {
		burnedPath, burnedExt, err = ex.burnSingle(ctx, m, localMain, isVideo, unitDir)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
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
		if err := ex.finalizeTo(res, burnedPath, rel, m); err != nil {
			return err
		}
		if !ex.opts.keepClean() {
			return nil
		}
		return ex.deliverClean(ctx, m, localMain, isVideo, unitDir, "clean", subdir, res)
	}
	return ex.deliverClean(ctx, m, localMain, isVideo, unitDir, "", subdir, res)
}

// deliverClean ships the overlay-free copy, applying the compression slider
// (lossless keeps original bytes; other levels re-encode).
func (ex *executor) deliverClean(ctx context.Context, m *match.Memory, localMain string, isVideo bool, unitDir, variant, subdir string, res *unitOut) error {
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
	return ex.finalizeTo(res, outPath, rel, m)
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
	cres, err := media.CompositeImage(localMain, localOverlay, out, plan.JPEGQuality(ex.opts.ImageCompression))
	if err != nil {
		return "", "", err
	}
	if cres.Resized {
		ex.warns.Add(report.OverlayDimMismatch, report.SevInfo, m.Main.MemberPath,
			"overlay dimensions differed from the photo; overlay was scaled to fit")
	}
	return out, ext, nil
}

// deliverUnprocessed ships an unreadable (suspected encrypted) file as-is.
func (ex *executor) deliverUnprocessed(m *match.Memory, localMain string, res *unitOut) error {
	rel := path.Join("unprocessed", path.Base(m.Main.MemberPath))
	if err := ex.finalizeTo(res, localMain, rel, m); err != nil {
		return err
	}
	ex.warns.Add(report.UnreadableFile, report.SevWarn, m.Main.MemberPath,
		"unreadable media (possibly My Eyes Only encrypted); copied to unprocessed/ as-is")
	res.skipped = true
	return nil
}

func (ex *executor) doGroup(ctx context.Context, g *group.Group, res *unitOut) error {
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
				sub := &unitOut{}
				if err := ex.doSingle(ctx, mm, sub); err != nil {
					ex.warns.Add(report.MetadataWriteFailed, report.SevError, mm.Main.MemberPath, "%v", err)
					continue
				}
				res.outputs = append(res.outputs, sub.outputs...)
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
		if err := ex.finalizeTo(res, joined, rel, first); err != nil {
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
	return ex.finalizeTo(res, joined, rel, first)
}
