// Package fixture generates synthetic Snapchat exports for tests and demos.
// The layout mirrors real 2025-2026 bundled exports: a primary zip with
// json/memories_history.json plus memories/, and optional secondary zips
// holding only memories/.
package fixture

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"time"

	"github.com/snapfix/snapfix/internal/export"
)

// Item describes one memory to synthesize.
type Item struct {
	Time      time.Time // capture instant, UTC
	Type      export.MediaType
	Lat, Lon  float64
	HasGPS    bool
	Overlay   bool   // add a -overlay.png sibling
	Thumbnail bool   // add a -thumbnail.jpg sibling
	UUID      string // auto-generated when empty

	OmitFromJSON bool // file exists but no JSON entry (FILE_NO_ENTRY)
	OmitFile     bool // JSON entry exists but no file (ENTRY_NO_FILE)
	Corrupt      bool // write garbage bytes ("encrypted" file simulation)
}

// Spec describes a whole synthetic export.
type Spec struct {
	Items []Item
	// SplitZips distributes media across N zips (min 1). JSON goes only in
	// the first, like real multi-part exports.
	SplitZips int
	// MtimeOffset shifts every member mtime, simulating an archive re-zipped
	// by a tool that wrote local-time DOS stamps.
	MtimeOffset time.Duration
	// FlattenMtimes destroys mtimes (folder output only), simulating
	// extraction tools that stamp files with the extraction time.
	FlattenMtimes bool
	// VideoBytes, when set, is used for video -main members instead of the
	// undecodable stub — integration tests supply a real ffmpeg-made clip.
	VideoBytes []byte
}

// MultiSnap appends n video segments spaced gap apart sharing one location.
func (s *Spec) MultiSnap(start time.Time, n int, gap time.Duration, lat, lon float64) {
	for i := 0; i < n; i++ {
		s.Items = append(s.Items, Item{
			Time: start.Add(time.Duration(i) * gap), Type: export.MediaVideo,
			Lat: lat, Lon: lon, HasGPS: true,
		})
	}
}

type rawEntry struct {
	Date             string `json:"Date"`
	MediaType        string `json:"Media Type"`
	Location         string `json:"Location"`
	DownloadLink     string `json:"Download Link"`
	MediaDownloadURL string `json:"Media Download Url"`
}

// GenerateZips writes the export zips into dir and returns their paths.
func GenerateZips(dir string, spec Spec) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	parts := spec.SplitZips
	if parts < 1 {
		parts = 1
	}
	writers := make([]*zip.Writer, parts)
	files := make([]*os.File, parts)
	paths := make([]string, parts)
	for i := 0; i < parts; i++ {
		name := "mydata.zip"
		if i > 0 {
			name = fmt.Sprintf("mydata-%d.zip", i)
		}
		paths[i] = filepath.Join(dir, name)
		f, err := os.Create(paths[i])
		if err != nil {
			return nil, err
		}
		files[i] = f
		writers[i] = zip.NewWriter(f)
	}

	addMember := func(zi int, name string, mtime time.Time, data []byte) error {
		hdr := &zip.FileHeader{Name: name, Method: zip.Store, Modified: mtime}
		w, err := writers[zi].CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	// Root/doc members in the primary zip.
	now := time.Now().UTC()
	if err := addMember(0, "index.html", now, []byte("<html></html>")); err != nil {
		return nil, err
	}
	if err := addMember(0, "html/memories_history.html", now, []byte("<html></html>")); err != nil {
		return nil, err
	}

	historyJSON, err := buildHistory(spec.Items)
	if err != nil {
		return nil, err
	}
	if err := addMember(0, "json/memories_history.json", now, historyJSON); err != nil {
		return nil, err
	}

	for idx, it := range spec.Items {
		if it.OmitFile {
			continue
		}
		zi := idx % parts
		mtime := it.Time.Add(spec.MtimeOffset)
		for _, m := range itemMembers(it, idx, spec.VideoBytes) {
			if err := addMember(zi, m.name, mtime, m.data); err != nil {
				return nil, err
			}
		}
	}

	for i := range writers {
		if err := writers[i].Close(); err != nil {
			return nil, err
		}
		if err := files[i].Close(); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// GenerateFolder writes the export as an extracted directory tree.
func GenerateFolder(dir string, spec Spec) error {
	histPath := filepath.Join(dir, "json", "memories_history.json")
	if err := os.MkdirAll(filepath.Dir(histPath), 0o755); err != nil {
		return err
	}
	historyJSON, err := buildHistory(spec.Items)
	if err != nil {
		return err
	}
	if err := os.WriteFile(histPath, historyJSON, 0o644); err != nil {
		return err
	}
	memDir := filepath.Join(dir, "memories")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		return err
	}
	for idx, it := range spec.Items {
		if it.OmitFile {
			continue
		}
		for _, m := range itemMembers(it, idx, spec.VideoBytes) {
			p := filepath.Join(dir, filepath.FromSlash(m.name))
			if err := os.WriteFile(p, m.data, 0o644); err != nil {
				return err
			}
			if !spec.FlattenMtimes {
				mtime := it.Time.Add(spec.MtimeOffset)
				if err := os.Chtimes(p, mtime, mtime); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func buildHistory(items []Item) ([]byte, error) {
	// Real exports are ordered newest-first.
	entries := make([]rawEntry, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.OmitFromJSON {
			continue
		}
		mt := "Image"
		if it.Type == export.MediaVideo {
			mt = "Video"
		}
		loc := ""
		if it.HasGPS {
			loc = fmt.Sprintf("Latitude, Longitude: %.6f, %.6f", it.Lat, it.Lon)
		}
		entries = append(entries, rawEntry{
			Date:      it.Time.UTC().Format("2006-01-02 15:04:05") + " UTC",
			MediaType: mt,
			Location:  loc,
		})
	}
	return json.MarshalIndent(map[string]any{"Saved Media": entries}, "", "  ")
}

type member struct {
	name string
	data []byte
}

func itemMembers(it Item, idx int, videoBytes []byte) []member {
	uuid := it.UUID
	if uuid == "" {
		uuid = fmt.Sprintf("%08x-0000-4000-8000-%012x", idx, idx)
	}
	date := it.Time.UTC().Format("2006-01-02")
	base := fmt.Sprintf("memories/%s_%s", date, uuid)

	var mainName string
	var mainData []byte
	if it.Type == export.MediaVideo {
		mainName = base + "-main.mp4"
		if len(videoBytes) > 0 {
			mainData = videoBytes
		} else {
			mainData = StubMP4()
		}
	} else {
		mainName = base + "-main.jpg"
		mainData = TinyJPEG(colorFor(idx))
	}
	if it.Corrupt {
		mainData = bytes.Repeat([]byte{0xDE, 0xAD}, 64)
	}
	out := []member{{mainName, mainData}}
	if it.Overlay {
		out = append(out, member{base + "-overlay.png", TinyOverlayPNG()})
	}
	if it.Thumbnail {
		out = append(out, member{base + "-thumbnail.jpg", TinyJPEG(colorFor(idx + 1))})
	}
	return out
}

func colorFor(i int) color.RGBA {
	return color.RGBA{R: uint8(37 * i), G: uint8(91 * i), B: uint8(151 * i), A: 255}
}

// TinyJPEG returns a real 16x16 JPEG filled with c.
func TinyJPEG(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

// TinyOverlayPNG returns a real 16x16 transparent PNG with an opaque center,
// like a caption overlay.
func TinyOverlayPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 6; y < 10; y++ {
		for x := 2; x < 14; x++ {
			img.Set(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// StubMP4 returns bytes that pass ftyp magic sniffing but are not decodable —
// enough for matcher/grouper tests; integration tests build real clips with
// ffmpeg.
func StubMP4() []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 24})
	buf.WriteString("ftypisom")
	buf.Write([]byte{0, 0, 2, 0})
	buf.WriteString("isomiso2mp41")
	buf.Write(bytes.Repeat([]byte{0}, 64))
	return buf.Bytes()
}
