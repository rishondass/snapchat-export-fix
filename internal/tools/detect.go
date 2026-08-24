// Package tools locates and drives the external processing binaries:
// exiftool (metadata), ffmpeg/ffprobe (video). Resolution order: the app's
// own tools dir (self-provisioned), next to the snapfix binary, then PATH.
package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Tool names.
const (
	ExifTool = "exiftool"
	FFmpeg   = "ffmpeg"
	FFprobe  = "ffprobe"
)

// Paths holds resolved absolute paths for the external tools. Empty string
// means not found.
type Paths struct {
	ExifTool string
	FFmpeg   string
	FFprobe  string
}

// Missing lists the tools that could not be found.
func (p Paths) Missing() []string {
	var out []string
	if p.ExifTool == "" {
		out = append(out, ExifTool)
	}
	if p.FFmpeg == "" {
		out = append(out, FFmpeg)
	}
	if p.FFprobe == "" {
		out = append(out, FFprobe)
	}
	return out
}

// Detect resolves all tools. toolsDir is the app-managed directory
// ($DATA_DIR/tools); pass "" to skip it.
func Detect(toolsDir string) Paths {
	return Paths{
		ExifTool: Find(ExifTool, toolsDir),
		FFmpeg:   Find(FFmpeg, toolsDir),
		FFprobe:  Find(FFprobe, toolsDir),
	}
}

// Find resolves one tool using the standard order.
func Find(name, toolsDir string) string {
	exe := name
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if toolsDir != "" {
		if p := filepath.Join(toolsDir, exe); isExecutable(p) {
			return p
		}
	}
	if self, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(self), exe); isExecutable(p) {
			return p
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		abs, err := filepath.Abs(p)
		if err == nil {
			return abs
		}
		return p
	}
	// Windows: the winget ExifTool package installs "exiftool(-k).exe"-style
	// launchers are avoided, but PATH normally has plain exiftool. No extra
	// heuristics here; provisioning (M10) is the durable answer.
	return ""
}

func isExecutable(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// InstallHint returns a per-OS suggestion for getting a missing tool.
func InstallHint(name string) string {
	switch runtime.GOOS {
	case "windows":
		return fmt.Sprintf("winget install %s", map[string]string{
			ExifTool: "OliverBetz.ExifTool", FFmpeg: "Gyan.FFmpeg", FFprobe: "Gyan.FFmpeg",
		}[name])
	case "darwin":
		return fmt.Sprintf("brew install %s", strings.TrimSuffix(name, "probe"))
	default:
		return fmt.Sprintf("sudo apt install %s (or your distro's equivalent)", map[string]string{
			ExifTool: "libimage-exiftool-perl", FFmpeg: "ffmpeg", FFprobe: "ffmpeg",
		}[name])
	}
}
