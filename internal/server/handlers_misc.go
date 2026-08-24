package server

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/snapfix/snapfix/internal/tools"
)

// systemInfo is computed once (tool probing costs a second or two).
type systemInfo struct {
	Version      string            `json:"version"`
	OS           string            `json:"os"`
	Cores        int               `json:"cores"`
	Tools        map[string]string `json:"tools"`
	MissingTools []string          `json:"missingTools"`
	GPU          *gpuInfo          `json:"gpu"`
	OutputDir    string            `json:"outputDir"`
	InputDir     string            `json:"inputDir"`
}

type gpuInfo struct {
	Vendor   string `json:"vendor"`
	Encoder  string `json:"encoder"`
	Sessions int    `json:"sessions"`
}

var (
	sysOnce sync.Once
	sysInfo systemInfo
)

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	sysOnce.Do(func() {
		p := tools.Detect(s.cfg.ToolsDir())
		info := systemInfo{
			Version:   s.version,
			OS:        runtime.GOOS,
			Cores:     runtime.NumCPU(),
			Tools:     map[string]string{},
			OutputDir: s.cfg.OutputDir,
			InputDir:  s.cfg.InputDir,
		}
		info.MissingTools = p.Missing()
		if info.MissingTools == nil {
			info.MissingTools = []string{}
		}
		for name, path := range map[string]string{
			tools.ExifTool: p.ExifTool, tools.FFmpeg: p.FFmpeg, tools.FFprobe: p.FFprobe,
		} {
			if path != "" {
				info.Tools[name] = shortVersion(name, path)
			}
		}
		if p.FFmpeg != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if hw := tools.ProbeHWAccel(ctx, p.FFmpeg, ""); hw != nil {
				info.GPU = &gpuInfo{Vendor: string(hw.Vendor), Encoder: hw.Encoder, Sessions: hw.DefaultSessions}
			}
		}
		sysInfo = info
	})
	writeJSON(w, sysInfo)
}

func shortVersion(name, path string) string {
	var args []string
	if name == tools.ExifTool {
		args = []string{"-ver"}
	} else {
		args = []string{"-version"}
	}
	out, err := exec.Command(path, args...).Output()
	if err != nil {
		return "unknown"
	}
	first := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	first = strings.TrimPrefix(first, name+" version ")
	if i := strings.Index(first, " "); i > 0 && len(first) > 12 {
		first = first[:i]
	}
	return first
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"inputDir":    s.cfg.InputDir,
		"outputDir":   s.cfg.OutputDir,
		"authEnabled": s.cfg.AuthToken != "",
	})
}

type browseEntry struct {
	Name            string `json:"name"`
	Path            string `json:"path"`
	Dir             bool   `json:"dir"`
	Size            int64  `json:"size"`
	LooksLikeExport bool   `json:"looksLikeExport"`
}

// handleBrowse lists a directory, jailed to the configured input root.
func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = s.cfg.InputDir
	}
	abs, err := filepath.Abs(p)
	if err != nil || !s.inJail(abs) {
		writeErr(w, http.StatusForbidden, "path outside the allowed input directory")
		return
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	out := make([]browseEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(abs, name)
		be := browseEntry{Name: name, Path: full, Dir: e.IsDir()}
		if info, err := e.Info(); err == nil && !e.IsDir() {
			be.Size = info.Size()
		}
		switch {
		case !e.IsDir() && strings.EqualFold(filepath.Ext(name), ".zip"):
			be.LooksLikeExport = true
		case e.IsDir():
			if _, err := os.Stat(filepath.Join(full, "json", "memories_history.json")); err == nil {
				be.LooksLikeExport = true
			} else if _, err := os.Stat(filepath.Join(full, "memories")); err == nil {
				be.LooksLikeExport = true
			}
		}
		out = append(out, be)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Dir != out[b].Dir {
			return out[a].Dir
		}
		return strings.ToLower(out[a].Name) < strings.ToLower(out[b].Name)
	})
	writeJSON(w, map[string]any{"path": abs, "entries": out})
}

// inJail reports whether abs lives under an allowed source root: the
// configured input directory or the app's own uploads directory.
func (s *Server) inJail(abs string) bool {
	for _, root := range []string{s.cfg.InputDir, s.uploadsRoot()} {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootAbs, abs)
		if err != nil {
			continue
		}
		if rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)) {
			return true
		}
	}
	return false
}
