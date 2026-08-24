package output

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Finalize moves tempPath to relPath under outDir and stamps the file's
// times with the capture time (so "sort by date" works even in apps that
// ignore metadata). Rename is atomic on the same volume; a copy fallback
// handles temp dirs on other volumes.
func Finalize(tempPath, outDir, relPath string, captureTime time.Time) (string, error) {
	finalPath := filepath.Join(outDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		if copyErr := copyFile(tempPath, finalPath); copyErr != nil {
			return "", fmt.Errorf("finalize %s: rename failed (%v) and copy failed: %w", relPath, err, copyErr)
		}
		_ = os.Remove(tempPath)
	}
	if !captureTime.IsZero() {
		if err := os.Chtimes(finalPath, captureTime, captureTime); err != nil {
			return finalPath, fmt.Errorf("set times on %s: %w", relPath, err)
		}
	}
	return finalPath, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".partial"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
