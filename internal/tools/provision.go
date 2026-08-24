package tools

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// provisioning downloads pinned builds of the external tools into the app's
// tools dir for platforms where that's practical:
//   - Windows: ffmpeg (gyan.dev release-essentials zip) + exiftool (official
//     64-bit zip with embedded Perl)
//   - macOS: ffmpeg/ffprobe (evermeet.cx zips) + exiftool (official tarball,
//     runs on the system Perl)
//   - Linux: static ffmpeg builds ship as .tar.xz (no stdlib decoder) and
//     every distro packages both tools — the package manager is the answer.
//
// Checksums: release builds pin SHA-256 in this manifest; an empty checksum
// (dev builds) downloads with a warning instead of failing.

type artifact struct {
	URL    string
	SHA256 string
	// Kind: "zip" or "tar.gz".
	Kind string
	// Extract maps archive-member suffixes to output names. A trailing "/"
	// in the value means "extract the whole directory under this name".
	Extract map[string]string
}

func manifest(goos, goarch string) map[string][]artifact {
	switch goos {
	case "windows":
		return map[string][]artifact{
			FFmpeg: {{
				URL:  "https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip",
				Kind: "zip",
				Extract: map[string]string{
					"/bin/ffmpeg.exe":  "ffmpeg.exe",
					"/bin/ffprobe.exe": "ffprobe.exe",
				},
			}},
			ExifTool: {{
				URL:  "https://exiftool.org/exiftool-13.39_64.zip",
				Kind: "zip",
				Extract: map[string]string{
					"exiftool(-k).exe": "exiftool.exe",
					"exiftool_files/":  "exiftool_files/",
				},
			}},
		}
	case "darwin":
		return map[string][]artifact{
			FFmpeg: {
				{
					URL: "https://evermeet.cx/ffmpeg/getrelease/ffmpeg/zip", Kind: "zip",
					Extract: map[string]string{"ffmpeg": "ffmpeg"},
				},
				{
					URL: "https://evermeet.cx/ffmpeg/getrelease/ffprobe/zip", Kind: "zip",
					Extract: map[string]string{"ffprobe": "ffprobe"},
				},
			},
			ExifTool: {{
				URL:  "https://exiftool.org/Image-ExifTool-13.39.tar.gz",
				Kind: "tar.gz",
				Extract: map[string]string{
					"__WHOLE__": "exiftool_dist/",
				},
			}},
		}
	default:
		return nil // Linux: use the package manager
	}
}

// Provision downloads and installs one tool into toolsDir. Returns the
// path of the primary binary.
func Provision(ctx context.Context, name, toolsDir string) error {
	arts, ok := manifest(runtime.GOOS, runtime.GOARCH)[name]
	if !ok || len(arts) == 0 {
		return fmt.Errorf("no automatic download for %s on %s — install it with: %s",
			name, runtime.GOOS, InstallHint(name))
	}
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		return err
	}
	for _, a := range arts {
		if err := fetchAndExtract(ctx, a, toolsDir); err != nil {
			return fmt.Errorf("provision %s: %w", name, err)
		}
	}
	// exiftool tarball installs need a shim that invokes the system perl.
	if name == ExifTool && runtime.GOOS == "darwin" {
		shim := filepath.Join(toolsDir, "exiftool")
		script := "#!/bin/sh\nexec perl \"$(dirname \"$0\")/exiftool_dist/exiftool\" \"$@\"\n"
		if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ProvisionMissing installs every missing tool.
func ProvisionMissing(ctx context.Context, toolsDir string, progress func(string)) error {
	p := Detect(toolsDir)
	for _, name := range p.Missing() {
		if name == FFprobe && len(manifest(runtime.GOOS, runtime.GOARCH)[FFprobe]) == 0 {
			continue // ffprobe rides along with the ffmpeg artifact on win
		}
		if progress != nil {
			progress("downloading " + name + "…")
		}
		if err := Provision(ctx, name, toolsDir); err != nil {
			return err
		}
	}
	if after := Detect(toolsDir); len(after.Missing()) > 0 {
		return fmt.Errorf("still missing after provisioning: %v", after.Missing())
	}
	return nil
}

func fetchAndExtract(ctx context.Context, a artifact, toolsDir string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", a.URL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<30))
	if err != nil {
		return err
	}

	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if a.SHA256 != "" && !strings.EqualFold(a.SHA256, got) {
		return fmt.Errorf("checksum mismatch for %s: got %s", a.URL, got)
	}
	if a.SHA256 == "" {
		fmt.Fprintf(os.Stderr, "warning: %s downloaded without a pinned checksum (sha256=%s)\n", path.Base(a.URL), got)
	}

	switch a.Kind {
	case "zip":
		return extractZip(data, a.Extract, toolsDir)
	case "tar.gz":
		return extractTarGz(data, a.Extract, toolsDir)
	default:
		return fmt.Errorf("unknown archive kind %q", a.Kind)
	}
}

func extractZip(data []byte, extract map[string]string, toolsDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		norm := strings.ReplaceAll(f.Name, "\\", "/")
		for suffix, out := range extract {
			var dst string
			switch {
			case strings.HasSuffix(out, "/"):
				// Directory capture: any member whose path contains the
				// suffix directory is placed under out preserving the tail.
				idx := strings.Index(norm, strings.TrimSuffix(suffix, "/")+"/")
				if idx < 0 {
					continue
				}
				tail := norm[idx+len(strings.TrimSuffix(suffix, "/"))+1:]
				dst = filepath.Join(toolsDir, filepath.FromSlash(strings.TrimSuffix(out, "/")), filepath.FromSlash(tail))
			case strings.HasSuffix(norm, suffix) || path.Base(norm) == suffix:
				dst = filepath.Join(toolsDir, out)
			default:
				continue
			}
			if err := writeZipMember(f, dst); err != nil {
				return err
			}
			found[suffix] = true
		}
	}
	for suffix := range extract {
		if !found[suffix] {
			return fmt.Errorf("archive missing expected member %q", suffix)
		}
	}
	return nil
}

func writeZipMember(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func extractTarGz(data []byte, extract map[string]string, toolsDir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	wholeDir := ""
	if out, ok := extract["__WHOLE__"]; ok {
		wholeDir = strings.TrimSuffix(out, "/")
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		norm := strings.ReplaceAll(hdr.Name, "\\", "/")
		if wholeDir != "" {
			// Strip the top-level directory (Image-ExifTool-x.y/...).
			parts := strings.SplitN(norm, "/", 2)
			if len(parts) < 2 {
				continue
			}
			dst := filepath.Join(toolsDir, wholeDir, filepath.FromSlash(parts[1]))
			if strings.Contains(parts[1], "..") {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)|0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil { //nolint:gosec // bounded by download cap
				out.Close()
				return err
			}
			out.Close()
		}
	}
	return nil
}
