package plan

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/media"
	"github.com/snapfix/snapfix/internal/tools"
)

// Estimate is a measured projection of output size and processing time for
// one compression-slider setting.
type Estimate struct {
	VideoLevel Level `json:"videoLevel"`
	ImageLevel Level `json:"imageLevel"`

	InputVideoBytes int64 `json:"inputVideoBytes"`
	InputImageBytes int64 `json:"inputImageBytes"`
	ProjectedBytes  int64 `json:"projectedBytes"`
	// ErrorMarginPct is derived from inter-sample variance (±).
	ErrorMarginPct float64 `json:"errorMarginPct"`

	VideoRatio float64 `json:"videoRatio"` // projected/input for video bytes
	ImageRatio float64 `json:"imageRatio"`

	// EncodeMBPerSec is the measured video encode throughput; 0 when no
	// video sampling ran. EstimatedEncode is the projected wall time.
	EncodeMBPerSec  float64       `json:"encodeMBPerSec"`
	EstimatedEncode time.Duration `json:"estimatedEncodeNs"`

	VideoSamples int `json:"videoSamples"`
	ImageSamples int `json:"imageSamples"`
}

// metadataOverhead approximates the size cost of inserted EXIF/QuickTime
// tags on untouched files.
const metadataOverhead = 1.002

// EstimateOptions bounds the sampling work.
type EstimateOptions struct {
	MaxVideoSamples int // 0 = 12
	MaxImageSamples int // 0 = 30
	SliceSeconds    int // 0 = 4
}

// Run measures compression ratios on a stratified sample of the user's own
// media and projects total output size. Static multipliers are wildly wrong
// across content; measuring real slices is what makes the UI numbers honest.
func RunEstimate(ctx context.Context, scan *ingest.ScanResult, mres *match.Result,
	videoLevel, imageLevel Level, toolPaths tools.Paths, opts EstimateOptions) (*Estimate, error) {

	if opts.MaxVideoSamples <= 0 {
		opts.MaxVideoSamples = 12
	}
	if opts.MaxImageSamples <= 0 {
		opts.MaxImageSamples = 30
	}
	if opts.SliceSeconds <= 0 {
		opts.SliceSeconds = 4
	}

	est := &Estimate{VideoLevel: videoLevel, ImageLevel: imageLevel}

	var videos, images []*match.Memory
	for _, m := range mres.Memories {
		if m.IsVideo() {
			videos = append(videos, m)
			est.InputVideoBytes += m.Main.Size
		} else {
			images = append(images, m)
			est.InputImageBytes += m.Main.Size
		}
	}

	srcByID := make(map[string]ingest.Source, len(scan.Sources))
	for _, s := range scan.Sources {
		srcByID[s.ID()] = s
	}
	tempDir, err := os.MkdirTemp("", "snapfix-est-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tempDir)

	est.VideoRatio = metadataOverhead
	est.ImageRatio = 1.0
	var ratios []float64

	if ForcesVideoReencode(videoLevel) && len(videos) > 0 {
		if toolPaths.FFmpeg == "" || toolPaths.FFprobe == "" {
			return nil, fmt.Errorf("ffmpeg required to estimate video compression")
		}
		ratio, mbps, samples, sampleRatios, err := sampleVideos(ctx, videos, srcByID, tempDir, videoLevel, opts)
		if err != nil {
			return nil, err
		}
		est.VideoRatio = ratio
		est.EncodeMBPerSec = mbps
		est.VideoSamples = samples
		ratios = append(ratios, sampleRatios...)
		if mbps > 0 {
			sec := float64(est.InputVideoBytes) / (1024 * 1024) / mbps
			est.EstimatedEncode = time.Duration(sec * float64(time.Second))
		}
	}

	if ForcesImageReencode(imageLevel) && len(images) > 0 {
		ratio, samples, sampleRatios, err := sampleImages(ctx, images, srcByID, tempDir, imageLevel, opts)
		if err != nil {
			return nil, err
		}
		est.ImageRatio = ratio
		est.ImageSamples = samples
		ratios = append(ratios, sampleRatios...)
	}

	est.ProjectedBytes = int64(float64(est.InputVideoBytes)*est.VideoRatio) +
		int64(float64(est.InputImageBytes)*est.ImageRatio)
	est.ErrorMarginPct = marginFrom(ratios)
	return est, nil
}

// stratify picks up to maxSamples items spread across size quartiles so tiny
// clips don't dominate the measurement.
func stratify(items []*match.Memory, maxSamples int) []*match.Memory {
	if len(items) <= maxSamples {
		return items
	}
	sorted := make([]*match.Memory, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].Main.Size < sorted[b].Main.Size })
	out := make([]*match.Memory, 0, maxSamples)
	step := float64(len(sorted)-1) / float64(maxSamples-1)
	seen := map[int]bool{}
	for i := 0; i < maxSamples; i++ {
		idx := int(math.Round(float64(i) * step))
		if !seen[idx] {
			seen[idx] = true
			out = append(out, sorted[idx])
		}
	}
	return out
}

func sampleVideos(ctx context.Context, videos []*match.Memory, srcByID map[string]ingest.Source,
	tempDir string, level Level, opts EstimateOptions) (ratio, mbps float64, n int, ratios []float64, err error) {

	toolPaths := tools.Detect("")
	samples := stratify(videos, opts.MaxVideoSamples)
	var inBytes, outBytes int64
	var encodeWall time.Duration

	for i, m := range samples {
		if err := ctx.Err(); err != nil {
			return 0, 0, 0, nil, err
		}
		local, err := extractTo(ctx, srcByID, m.Main, filepath.Join(tempDir, fmt.Sprintf("v%d.%s", i, m.Main.Ext)))
		if err != nil {
			continue
		}
		if k, err := media.SniffFile(local); err != nil || k != media.KindMP4 {
			continue // encrypted/corrupt files don't participate
		}
		info, err := tools.Probe(ctx, toolPaths.FFprobe, local)
		if err != nil {
			continue
		}
		slice := local
		sliceDur := info.DurationS
		if info.DurationS > float64(opts.SliceSeconds)+1 {
			slice = filepath.Join(tempDir, fmt.Sprintf("v%d-slice.mp4", i))
			mid := math.Max(0, info.DurationS/2-float64(opts.SliceSeconds)/2)
			if err := tools.CopySlice(ctx, toolPaths.FFmpeg, local, slice, mid, float64(opts.SliceSeconds)); err != nil {
				continue
			}
			sliceDur = float64(opts.SliceSeconds)
		}
		sliceInfo, err := os.Stat(slice)
		if err != nil {
			continue
		}
		enc := filepath.Join(tempDir, fmt.Sprintf("v%d-enc.mp4", i))
		start := time.Now()
		if err := tools.Reencode(ctx, toolPaths.FFmpeg, slice, enc, VideoEncode(level)); err != nil {
			continue
		}
		encodeWall += time.Since(start)
		encInfo, err := os.Stat(enc)
		if err != nil {
			continue
		}
		inBytes += sliceInfo.Size()
		outBytes += encInfo.Size()
		ratios = append(ratios, float64(encInfo.Size())/float64(sliceInfo.Size()))
		n++
		_ = sliceDur
	}
	if n == 0 || inBytes == 0 {
		return metadataOverhead, 0, 0, nil, nil
	}
	ratio = float64(outBytes) / float64(inBytes)
	if encodeWall > 0 {
		mbps = float64(inBytes) / (1024 * 1024) / encodeWall.Seconds()
	}
	return ratio, mbps, n, ratios, nil
}

func sampleImages(ctx context.Context, images []*match.Memory, srcByID map[string]ingest.Source,
	tempDir string, level Level, opts EstimateOptions) (ratio float64, n int, ratios []float64, err error) {

	samples := stratify(images, opts.MaxImageSamples)
	q := JPEGQuality(level)
	var inBytes, outBytes int64
	for i, m := range samples {
		if err := ctx.Err(); err != nil {
			return 0, 0, nil, err
		}
		local, err := extractTo(ctx, srcByID, m.Main, filepath.Join(tempDir, fmt.Sprintf("i%d.%s", i, m.Main.Ext)))
		if err != nil {
			continue
		}
		if k, err := media.SniffFile(local); err != nil || k == media.KindUnknown || k == media.KindMP4 {
			continue
		}
		out := filepath.Join(tempDir, fmt.Sprintf("i%d-enc.jpg", i))
		if err := media.RecompressImage(local, out, q); err != nil {
			continue
		}
		li, err1 := os.Stat(local)
		lo, err2 := os.Stat(out)
		if err1 != nil || err2 != nil {
			continue
		}
		inBytes += li.Size()
		outBytes += lo.Size()
		ratios = append(ratios, float64(lo.Size())/float64(li.Size()))
		n++
	}
	if n == 0 || inBytes == 0 {
		return 1.0, 0, nil, nil
	}
	return float64(outBytes) / float64(inBytes), n, ratios, nil
}

// marginFrom converts sample-ratio spread into a ± percentage.
func marginFrom(ratios []float64) float64 {
	if len(ratios) < 2 {
		return 0
	}
	var sum float64
	for _, r := range ratios {
		sum += r
	}
	mean := sum / float64(len(ratios))
	var varSum float64
	for _, r := range ratios {
		varSum += (r - mean) * (r - mean)
	}
	sd := math.Sqrt(varSum / float64(len(ratios)-1))
	if mean == 0 {
		return 0
	}
	// 95%-ish interval on the mean ratio, expressed as % of projection.
	return 2 * sd / math.Sqrt(float64(len(ratios))) / mean * 100
}

func extractTo(ctx context.Context, srcByID map[string]ingest.Source, f ingest.MediaFile, dst string) (string, error) {
	src, ok := srcByID[f.SourceID]
	if !ok {
		return "", fmt.Errorf("unknown source %s", f.SourceID)
	}
	rc, err := src.OpenMember(ctx, f.MemberPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return "", err
	}
	return dst, out.Close()
}
