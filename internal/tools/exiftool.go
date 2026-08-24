package tools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
)

// brokenWorker marks protocol/pipe failures that require recycling the
// process, as opposed to exiftool reporting an error about a file.
type brokenWorker struct{ err error }

func (b *brokenWorker) Error() string { return b.err.Error() }
func (b *brokenWorker) Unwrap() error { return b.err }

// ExifWorker is one persistent `exiftool -stay_open True` process. A
// metadata write through a warm worker costs ~10ms versus ~300ms for a
// fresh process spawn — the difference between minutes and days at scale.
type ExifWorker struct {
	path   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *bufio.Reader
	seq    atomic.Int64
	mu     sync.Mutex
}

// StartExifWorker launches the stay_open process.
func StartExifWorker(exiftoolPath string) (*ExifWorker, error) {
	cmd := exec.Command(exiftoolPath, "-stay_open", "True", "-@", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start exiftool: %w", err)
	}
	return &ExifWorker{
		path:   exiftoolPath,
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReader(stdout),
		stderr: bufio.NewReader(stderr),
	}, nil
}

// Run executes one exiftool command (args + target files) inside the warm
// process and returns its stdout. Errors reported by exiftool on stderr
// become a non-nil error.
func (w *ExifWorker) Run(ctx context.Context, args ...string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	n := w.seq.Add(1)
	errMarker := fmt.Sprintf("{stderr-done-%d}", n)

	var sb strings.Builder
	for _, a := range args {
		// The -@ argfile protocol takes one argument per line, verbatim —
		// no quoting or escaping. Newlines cannot appear inside args.
		if strings.ContainsAny(a, "\r\n") {
			return "", fmt.Errorf("exiftool arg contains newline: %q", a)
		}
		sb.WriteString(a)
		sb.WriteString("\n")
	}
	// -echo4 prints AFTER processing to stderr, delimiting that stream.
	sb.WriteString("-echo4\n")
	sb.WriteString(errMarker + "\n")
	fmt.Fprintf(&sb, "-execute%d\n", n)

	if _, err := io.WriteString(w.stdin, sb.String()); err != nil {
		return "", &brokenWorker{fmt.Errorf("exiftool stdin: %w", err)}
	}

	readyMarker := fmt.Sprintf("{ready%d}", n)
	out, err := readUntilLine(w.stdout, readyMarker)
	if err != nil {
		return "", &brokenWorker{fmt.Errorf("exiftool stdout: %w", err)}
	}
	errOut, err := readUntilLine(w.stderr, errMarker)
	if err != nil {
		return "", &brokenWorker{fmt.Errorf("exiftool stderr: %w", err)}
	}

	if hasExifError(errOut) {
		return out, fmt.Errorf("exiftool: %s", strings.TrimSpace(errOut))
	}
	return out, nil
}

// readUntilLine consumes lines until one equals marker (after trimming),
// returning everything before it.
func readUntilLine(r *bufio.Reader, marker string) (string, error) {
	var sb strings.Builder
	for {
		line, err := r.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == marker {
			return sb.String(), nil
		}
		sb.WriteString(line)
		if err != nil {
			return sb.String(), fmt.Errorf("stream ended before %q: %w", marker, err)
		}
	}
}

func hasExifError(stderr string) bool {
	for _, line := range strings.Split(stderr, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "Error") || strings.HasPrefix(l, "Can't") {
			return true
		}
	}
	return false
}

// Close asks the process to exit cleanly.
func (w *ExifWorker) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = io.WriteString(w.stdin, "-stay_open\nFalse\n")
	_ = w.stdin.Close()
	return w.cmd.Wait()
}

// ExifPool is a fixed-size pool of warm exiftool workers.
type ExifPool struct {
	workers chan *ExifWorker
	all     []*ExifWorker
	path    string
}

// NewExifPool starts size workers.
func NewExifPool(exiftoolPath string, size int) (*ExifPool, error) {
	if size < 1 {
		size = 1
	}
	p := &ExifPool{workers: make(chan *ExifWorker, size), path: exiftoolPath}
	for i := 0; i < size; i++ {
		w, err := StartExifWorker(exiftoolPath)
		if err != nil {
			p.Close()
			return nil, err
		}
		p.all = append(p.all, w)
		p.workers <- w
	}
	return p, nil
}

// Run borrows a worker for one command. If the worker's pipe broke, a fresh
// worker replaces it before the error is returned so the pool self-heals.
func (p *ExifPool) Run(ctx context.Context, args ...string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case w := <-p.workers:
		out, err := w.Run(ctx, args...)
		var broken *brokenWorker
		if errors.As(err, &broken) {
			// Protocol-level failure: recycle the process.
			_ = w.cmd.Process.Kill()
			_ = w.cmd.Wait()
			if fresh, startErr := StartExifWorker(p.path); startErr == nil {
				p.workers <- fresh
			} else {
				p.workers <- w // better a broken worker than a starved pool
			}
			return out, err
		}
		p.workers <- w
		return out, err
	}
}

// Close shuts all workers down.
func (p *ExifPool) Close() {
	for _, w := range p.all {
		_ = w.Close()
	}
}

// Version returns the exiftool version string (also a health check).
func (p *ExifPool) Version(ctx context.Context) (string, error) {
	out, err := p.Run(ctx, "-ver")
	return strings.TrimSpace(out), err
}
