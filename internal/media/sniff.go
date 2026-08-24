// Package media holds pixel-level operations: format sniffing and (from M4)
// overlay compositing.
package media

import (
	"bytes"
	"fmt"
	"io"
	"os"
)

// Kind is a sniffed container format.
type Kind int

const (
	KindUnknown Kind = iota
	KindJPEG
	KindPNG
	KindWebP
	KindGIF
	KindMP4 // any ISO-BMFF (mp4/mov/m4v/heic)
)

func (k Kind) String() string {
	switch k {
	case KindJPEG:
		return "jpeg"
	case KindPNG:
		return "png"
	case KindWebP:
		return "webp"
	case KindGIF:
		return "gif"
	case KindMP4:
		return "mp4"
	default:
		return "unknown"
	}
}

// Sniff identifies the real format from magic bytes. Snapchat exports can
// contain unreadable (suspected My-Eyes-Only-encrypted) files whose
// extensions lie; those come back KindUnknown.
func Sniff(header []byte) Kind {
	if len(header) < 12 {
		return KindUnknown
	}
	switch {
	case bytes.HasPrefix(header, []byte{0xFF, 0xD8, 0xFF}):
		return KindJPEG
	case bytes.HasPrefix(header, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
		return KindPNG
	case bytes.HasPrefix(header, []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")):
		return KindWebP
	case bytes.HasPrefix(header, []byte("GIF87a")) || bytes.HasPrefix(header, []byte("GIF89a")):
		return KindGIF
	case bytes.Equal(header[4:8], []byte("ftyp")):
		return KindMP4
	default:
		return KindUnknown
	}
}

// SniffFile reads the first bytes of path and sniffs them.
func SniffFile(path string) (Kind, error) {
	f, err := os.Open(path)
	if err != nil {
		return KindUnknown, err
	}
	defer f.Close()
	header := make([]byte, 16)
	n, err := io.ReadFull(f, header)
	if err != nil && n < 12 {
		return KindUnknown, fmt.Errorf("read header: %w", err)
	}
	return Sniff(header[:n]), nil
}

// Readable reports whether the sniffed kind is a format we can process.
func Readable(k Kind) bool { return k != KindUnknown }
