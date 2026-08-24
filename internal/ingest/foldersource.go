package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FolderSource reads a pre-extracted export directory. Extraction usually
// destroys the zip's member mtimes, so downstream matching may run in
// degraded mode; ModTime is still reported for calibration to decide.
type FolderSource struct {
	root        string
	historyPath string // absolute path, "" if absent
}

// OpenFolder scans a directory tree that contains a memories/ folder and,
// for the primary export part, json/memories_history.json.
func OpenFolder(root string) (*FolderSource, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("open folder %s: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("open folder %s: not a directory", root)
	}
	s := &FolderSource{root: root}
	// Locate memories_history.json anywhere shallow in the tree (root, json/,
	// or one mydata~*/json/ level down).
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if s.historyPath == "" && isHistoryMember(p) {
			s.historyPath = p
		}
		return nil
	})
	return s, nil
}

func (s *FolderSource) ID() string { return s.root }

func (s *FolderSource) List(ctx context.Context) ([]MediaFile, error) {
	var out []MediaFile
	err := filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(s.root, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if !isMemoriesMember(rel) {
			return nil
		}
		datePrefix, uuid, role, ext, ok := ParseMediaName(d.Name())
		if !ok {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		out = append(out, MediaFile{
			SourceID:   s.root,
			MemberPath: rel,
			UUID:       uuid,
			DatePrefix: datePrefix,
			Role:       role,
			Ext:        ext,
			Size:       info.Size(),
			ModTime:    info.ModTime().UTC(),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan folder %s: %w", s.root, err)
	}
	return out, nil
}

func (s *FolderSource) OpenMember(ctx context.Context, memberPath string) (io.ReadCloser, error) {
	clean := filepath.Clean(filepath.FromSlash(memberPath))
	if strings.Contains(clean, "..") {
		return nil, fmt.Errorf("folder %s: invalid member path %q", s.root, memberPath)
	}
	return os.Open(filepath.Join(s.root, clean))
}

func (s *FolderSource) HistoryJSON(ctx context.Context) (io.ReadCloser, error) {
	if s.historyPath == "" {
		return nil, nil
	}
	return os.Open(s.historyPath)
}

// Fingerprint hashes the relative paths, sizes, and mtimes of all media
// members. Content is not read (1 TB folders); a swapped-in-place same-size
// same-mtime file defeats this, which is acceptable for resume validation.
func (s *FolderSource) Fingerprint() (string, error) {
	files, err := s.List(context.Background())
	if err != nil {
		return "", err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].MemberPath < files[j].MemberPath })
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s|%d|%d\n", f.MemberPath, f.Size, f.ModTime.Unix())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *FolderSource) Close() error { return nil }
