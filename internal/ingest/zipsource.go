package ingest

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
)

// ZipSource reads a Snapchat export zip via its central directory.
type ZipSource struct {
	path string
	rc   *zip.ReadCloser
	// byName indexes members for OpenMember.
	byName map[string]*zip.File
	// historyName is the member path of memories_history.json, "" if absent.
	historyName string
}

// OpenZip opens an export zip. The whole archive is never read here — only
// the end-of-central-directory record and member headers.
func OpenZip(zipPath string) (*ZipSource, error) {
	rc, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	s := &ZipSource{path: zipPath, rc: rc, byName: make(map[string]*zip.File, len(rc.File))}
	for _, f := range rc.File {
		s.byName[f.Name] = f
		if s.historyName == "" && isHistoryMember(f.Name) {
			s.historyName = f.Name
		}
	}
	return s, nil
}

func (s *ZipSource) ID() string { return s.path }

func (s *ZipSource) List(ctx context.Context) ([]MediaFile, error) {
	var out []MediaFile
	for _, f := range s.rc.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.FileInfo().IsDir() || !isMemoriesMember(f.Name) {
			continue
		}
		base := path.Base(f.Name)
		datePrefix, uuid, role, ext, ok := ParseMediaName(base)
		if !ok {
			continue
		}
		out = append(out, MediaFile{
			SourceID:   s.path,
			MemberPath: f.Name,
			UUID:       uuid,
			DatePrefix: datePrefix,
			Role:       role,
			Ext:        ext,
			Size:       int64(f.UncompressedSize64),
			ModTime:    f.Modified.UTC(),
		})
	}
	return out, nil
}

func (s *ZipSource) OpenMember(ctx context.Context, memberPath string) (io.ReadCloser, error) {
	f, ok := s.byName[memberPath]
	if !ok {
		return nil, fmt.Errorf("zip %s: no member %q", s.path, memberPath)
	}
	return f.Open()
}

func (s *ZipSource) HistoryJSON(ctx context.Context) (io.ReadCloser, error) {
	if s.historyName == "" {
		return nil, nil
	}
	return s.byName[s.historyName].Open()
}

// Fingerprint hashes the central directory (names, sizes, CRCs, mtimes) —
// cheap, and any content change to the archive changes member CRCs.
func (s *ZipSource) Fingerprint() (string, error) {
	h := sha256.New()
	names := make([]string, 0, len(s.rc.File))
	for _, f := range s.rc.File {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	for _, name := range names {
		f := s.byName[name]
		fmt.Fprintf(h, "%s|%d|%08x|%d\n", f.Name, f.UncompressedSize64, f.CRC32, f.Modified.Unix())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *ZipSource) Close() error { return s.rc.Close() }
