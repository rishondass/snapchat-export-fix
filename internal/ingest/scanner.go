package ingest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/snapfix/snapfix/internal/export"
)

// ScanResult is the combined metadata view over all selected sources.
type ScanResult struct {
	Sources []Source
	History *export.History
	// HistorySource is the source that supplied memories_history.json.
	HistorySource Source
	Files         []MediaFile
}

// Close closes all opened sources.
func (s *ScanResult) Close() {
	for _, src := range s.Sources {
		_ = src.Close()
	}
}

// OpenPath opens a source by path: .zip files become ZipSources, directories
// become FolderSources.
func OpenPath(p string) (Source, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return OpenFolder(p)
	}
	if strings.EqualFold(filepath.Ext(p), ".zip") {
		return OpenZip(p)
	}
	return nil, fmt.Errorf("%s: not a zip or directory", p)
}

// Scan opens every path, locates the single memories_history.json across
// them (the primary export part), and lists all media members. Metadata
// only — no media bytes are read.
func Scan(ctx context.Context, paths []string) (*ScanResult, error) {
	res := &ScanResult{}
	for _, p := range paths {
		src, err := OpenPath(p)
		if err != nil {
			res.Close()
			return nil, err
		}
		res.Sources = append(res.Sources, src)
	}
	for _, src := range res.Sources {
		rc, err := src.HistoryJSON(ctx)
		if err != nil {
			res.Close()
			return nil, fmt.Errorf("read history from %s: %w", src.ID(), err)
		}
		if rc == nil {
			continue
		}
		if res.History != nil {
			rc.Close()
			continue // extra copies are identical; first wins
		}
		hist, err := export.ParseHistory(rc)
		rc.Close()
		if err != nil {
			res.Close()
			return nil, fmt.Errorf("%s: %w", src.ID(), err)
		}
		res.History = hist
		res.HistorySource = src
	}
	if res.History == nil {
		res.Close()
		return nil, fmt.Errorf("no memories_history.json found in any source — include the primary export zip (the one containing the json/ folder)")
	}
	for _, src := range res.Sources {
		files, err := src.List(ctx)
		if err != nil {
			res.Close()
			return nil, fmt.Errorf("list %s: %w", src.ID(), err)
		}
		res.Files = append(res.Files, files...)
	}
	return res, nil
}
