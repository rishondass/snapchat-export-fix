package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Chunked resumable uploads for smaller exports (the mounted-volume path is
// the primary route for very large ones). Uploads live under
// DataDir/uploads/<id>/ and are tracked on disk — no DB state needed.

const maxChunkSize = 64 << 20 // 64 MiB

type uploadMeta struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

func (s *Server) uploadDir(id string) string {
	return filepath.Join(s.cfg.DataDir, "uploads", id)
}

// uploadsRoot is also an allowed source root (see inJail extension).
func (s *Server) uploadsRoot() string { return filepath.Join(s.cfg.DataDir, "uploads") }

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) {
	var meta uploadMeta
	if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if meta.Size <= 0 || meta.Filename == "" {
		writeErr(w, http.StatusBadRequest, "filename and size required")
		return
	}
	if !strings.EqualFold(filepath.Ext(meta.Filename), ".zip") {
		writeErr(w, http.StatusBadRequest, "only export .zip files can be uploaded")
		return
	}

	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	id := hex.EncodeToString(idBytes)
	dir := s.uploadDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	metaJSON, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), metaJSON, 0o644); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "file.part"), nil, 0o644); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"id": id})
}

func (s *Server) loadUpload(w http.ResponseWriter, r *http.Request) (id string, meta uploadMeta, ok bool) {
	id = r.PathValue("id")
	if strings.ContainsAny(id, `/\.`) || id == "" {
		writeErr(w, http.StatusBadRequest, "bad upload id")
		return "", meta, false
	}
	data, err := os.ReadFile(filepath.Join(s.uploadDir(id), "meta.json"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "upload not found")
		return "", meta, false
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return "", meta, false
	}
	return id, meta, true
}

// handleUploadChunk appends one chunk. The path's offset must equal the
// current file size; on mismatch the client gets 409 with the good offset
// so it can resume (e.g. after a tab reload).
func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	id, meta, ok := s.loadUpload(w, r)
	if !ok {
		return
	}
	offset, err := strconv.ParseInt(r.PathValue("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeErr(w, http.StatusBadRequest, "bad offset")
		return
	}
	partPath := filepath.Join(s.uploadDir(id), "file.part")
	info, err := os.Stat(partPath)
	if err != nil {
		writeErr(w, http.StatusNotFound, "upload not found")
		return
	}
	if info.Size() != offset {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]int64{"receivedBytes": info.Size()})
		return
	}
	f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, maxChunkSize+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		writeErr(w, http.StatusInternalServerError, "chunk write failed")
		return
	}
	if n > maxChunkSize {
		writeErr(w, http.StatusRequestEntityTooLarge, "chunk exceeds 64 MiB")
		return
	}
	if offset+n > meta.Size {
		writeErr(w, http.StatusBadRequest, "upload exceeds declared size")
		return
	}
	writeJSON(w, map[string]int64{"receivedBytes": offset + n})
}

func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	id, meta, ok := s.loadUpload(w, r)
	if !ok {
		return
	}
	var received int64
	if info, err := os.Stat(filepath.Join(s.uploadDir(id), "file.part")); err == nil {
		received = info.Size()
	} else if info, err := os.Stat(filepath.Join(s.uploadDir(id), sanitizeFilename(meta.Filename))); err == nil {
		received = info.Size() // already completed
	}
	writeJSON(w, map[string]any{"filename": meta.Filename, "size": meta.Size, "receivedBytes": received})
}

// handleUploadComplete verifies the size and promotes file.part to its real
// name; the returned path is usable as a job source.
func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	id, meta, ok := s.loadUpload(w, r)
	if !ok {
		return
	}
	partPath := filepath.Join(s.uploadDir(id), "file.part")
	info, err := os.Stat(partPath)
	if err != nil {
		writeErr(w, http.StatusNotFound, "upload not found")
		return
	}
	if info.Size() != meta.Size {
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("upload incomplete: %d of %d bytes", info.Size(), meta.Size))
		return
	}
	finalPath := filepath.Join(s.uploadDir(id), sanitizeFilename(meta.Filename))
	if err := os.Rename(partPath, finalPath); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"path": finalPath})
}

func sanitizeFilename(name string) string {
	name = filepath.Base(filepath.FromSlash(name))
	name = strings.Map(func(r rune) rune {
		switch r {
		case ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "upload.zip"
	}
	return name
}
