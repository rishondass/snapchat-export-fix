package media

import (
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decode-only webp support

	_ "image/gif" // registered decoders for image.Decode
)

// CompositeResult reports what happened during compositing.
type CompositeResult struct {
	// Resized is true when the overlay dimensions differed from the base and
	// the overlay was scaled to fit (worth a warning: Snapchat overlays
	// normally match exactly).
	Resized bool
}

// CompositeImage alpha-blends overlayPath (transparent PNG) over basePath
// and writes the result to outPath. The output format follows the base:
// PNG base → PNG out, everything else → JPEG at the given quality.
func CompositeImage(basePath, overlayPath, outPath string, jpegQuality int) (CompositeResult, error) {
	var res CompositeResult

	base, baseFmt, err := decodeFile(basePath)
	if err != nil {
		return res, fmt.Errorf("decode base: %w", err)
	}
	overlay, _, err := decodeFile(overlayPath)
	if err != nil {
		return res, fmt.Errorf("decode overlay: %w", err)
	}

	bounds := base.Bounds()
	canvas := image.NewRGBA(bounds)
	xdraw.Draw(canvas, bounds, base, bounds.Min, xdraw.Src)

	if !overlay.Bounds().Eq(bounds) {
		res.Resized = true
		scaled := image.NewRGBA(bounds)
		xdraw.CatmullRom.Scale(scaled, bounds, overlay, overlay.Bounds(), xdraw.Over, nil)
		xdraw.Draw(canvas, bounds, scaled, bounds.Min, xdraw.Over)
	} else {
		xdraw.Draw(canvas, bounds, overlay, overlay.Bounds().Min, xdraw.Over)
	}

	out, err := os.Create(outPath)
	if err != nil {
		return res, err
	}
	defer out.Close()

	if baseFmt == "png" {
		if err := png.Encode(out, canvas); err != nil {
			return res, fmt.Errorf("encode png: %w", err)
		}
	} else {
		if jpegQuality <= 0 || jpegQuality > 100 {
			jpegQuality = 95
		}
		if err := jpeg.Encode(out, canvas, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return res, fmt.Errorf("encode jpeg: %w", err)
		}
	}
	return res, out.Sync()
}

// RecompressImage re-encodes a photo at the given JPEG quality (compression
// slider ≠ lossless). PNG stays PNG (lossless format — recompression would
// not shrink pixels); JPEG/WebP/GIF become JPEG at quality q.
func RecompressImage(inPath, outPath string, q int) error {
	img, format, err := decodeFile(inPath)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	if format == "png" {
		if err := png.Encode(out, img); err != nil {
			return err
		}
	} else {
		if q <= 0 || q > 100 {
			q = 90
		}
		if err := jpeg.Encode(out, img, &jpeg.Options{Quality: q}); err != nil {
			return err
		}
	}
	return out.Sync()
}

func decodeFile(path string) (image.Image, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	img, format, err := image.Decode(f)
	return img, format, err
}
