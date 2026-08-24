package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/server"
	"github.com/snapfix/snapfix/internal/store"
	"github.com/snapfix/snapfix/web"
)

func serveCmd() *cobra.Command {
	var bind string
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the snapfix web UI (the default when run without arguments)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(bind, noBrowser)
		},
	}
	cmd.Flags().StringVar(&bind, "bind", "", "listen address (default SNAPFIX_BIND or :8080)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "do not open the browser on start")
	return cmd
}

func runServe(bindOverride string, noBrowser bool) error {
	cfg := config.Load()
	if bindOverride != "" {
		cfg.Bind = bindOverride
	}
	for _, dir := range []string{cfg.DataDir, cfg.OutputDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	mgr := engine.New(st)
	if err := mgr.Recover(); err != nil {
		slog.Warn("crash recovery", "err", err)
	}

	srv := server.New(cfg, st, mgr, web.Dist(), version)

	ln, err := net.Listen("tcp", cfg.Bind)
	if err != nil {
		return err
	}
	url := browseURL(cfg.Bind)
	fmt.Printf("snapfix %s\n  UI:     %s\n  input:  %s\n  output: %s\n  data:   %s\n",
		version, url, cfg.InputDir, cfg.OutputDir, cfg.DataDir)
	if cfg.AuthToken != "" {
		fmt.Println("  auth:   bearer token required")
	}

	if !noBrowser && shouldOpenBrowser() {
		go func() {
			time.Sleep(300 * time.Millisecond)
			openBrowser(url)
		}()
	}

	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func browseURL(bind string) string {
	host, port, err := net.SplitHostPort(bind)
	if err != nil {
		return "http://localhost:8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	return fmt.Sprintf("http://%s:%s", host, port)
}

// shouldOpenBrowser avoids popping browsers in containers/SSH sessions.
func shouldOpenBrowser() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return false
	}
	return true
}

func openBrowser(url string) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
