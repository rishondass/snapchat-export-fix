package server

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/snapfix/snapfix/internal/engine"
)

// jobOutDir extracts the job's output directory from its stored config.
func jobOutDir(configJSON []byte) (string, error) {
	var cfg engine.JobConfig
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return "", err
	}
	if cfg.Options.OutDir == "" {
		return "", fmt.Errorf("job has no output directory")
	}
	return cfg.Options.OutDir, nil
}

type treeEntry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Dir  bool   `json:"dir"`
}

func (s *Server) handleOutputTree(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	outDir, err := jobOutDir(job.Config)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	entries := []treeEntry{}
	_ = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(outDir, p)
		if relErr != nil {
			return nil
		}
		info, infoErr := d.Info()
		var size int64
		if infoErr == nil {
			size = info.Size()
		}
		entries = append(entries, treeEntry{Path: filepath.ToSlash(rel), Size: size})
		return nil
	})
	writeJSON(w, map[string]any{"root": outDir, "entries": entries})
}

// handleOutputFile streams one output file: /api/output/file?job=1&path=rel
func (s *Server) handleOutputFile(w http.ResponseWriter, r *http.Request) {
	jobID, err := strconv.ParseInt(r.URL.Query().Get("job"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad job id")
		return
	}
	job, err := s.st.GetJob(jobID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "job not found")
		return
	}
	outDir, err := jobOutDir(job.Config)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rel := filepath.Clean(filepath.FromSlash(r.URL.Query().Get("path")))
	if rel == "" || strings.Contains(rel, "..") || filepath.IsAbs(rel) {
		writeErr(w, http.StatusForbidden, "invalid path")
		return
	}
	http.ServeFile(w, r, filepath.Join(outDir, rel))
}

// handleOutputZip streams the whole output tree as a store-method zip
// (media doesn't compress; store mode keeps this CPU-free).
func (s *Server) handleOutputZip(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	outDir, err := jobOutDir(job.Config)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="snapfix-job-%d.zip"`, job.ID))
	zw := zip.NewWriter(w)
	defer zw.Close()

	_ = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(outDir, p)
		if relErr != nil {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		hdr := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Store, Modified: info.ModTime()}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		_, err = io.Copy(fw, f)
		return err
	})
}
