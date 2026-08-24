// Package config resolves runtime configuration from environment variables
// with sensible defaults for both Docker (/input, /output, /data volumes)
// and bare-metal (OS-conventional user directories) deployments.
package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// Config is the server/CLI runtime configuration.
type Config struct {
	Bind      string // listen address
	DataDir   string // SQLite DB, tools dir, temp
	InputDir  string // jail root for the server-side source browser
	OutputDir string // parent for per-job output directories
	TempDir   string // scratch space for unit processing
	AuthToken string // non-empty enables bearer auth
	DefaultTZ string // fallback timezone for memories without GPS
}

// Load reads SNAPFIX_* env vars and applies defaults.
func Load() Config {
	c := Config{
		Bind:      env("SNAPFIX_BIND", ":8080"),
		AuthToken: os.Getenv("SNAPFIX_AUTH_TOKEN"),
		DefaultTZ: env("SNAPFIX_DEFAULT_TZ", "UTC"),
	}

	c.DataDir = os.Getenv("SNAPFIX_DATA_DIR")
	if c.DataDir == "" {
		if dirExists("/data") {
			c.DataDir = "/data"
		} else if ucd, err := os.UserConfigDir(); err == nil {
			c.DataDir = filepath.Join(ucd, "snapfix")
		} else {
			c.DataDir = ".snapfix"
		}
	}

	c.InputDir = os.Getenv("SNAPFIX_INPUT_DIR")
	if c.InputDir == "" {
		if dirExists("/input") {
			c.InputDir = "/input"
		} else if home, err := os.UserHomeDir(); err == nil {
			c.InputDir = home
		} else {
			c.InputDir = "."
		}
	}

	c.OutputDir = os.Getenv("SNAPFIX_OUTPUT_DIR")
	if c.OutputDir == "" {
		if dirExists("/output") {
			c.OutputDir = "/output"
		} else {
			c.OutputDir = filepath.Join(c.DataDir, "output")
		}
	}

	c.TempDir = env("SNAPFIX_TEMP_DIR", "")
	return c
}

// ToolsDir is where self-provisioned ffmpeg/exiftool binaries live.
func (c Config) ToolsDir() string { return filepath.Join(c.DataDir, "tools") }

// DBPath is the SQLite database location.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "snapfix.db") }

// EnvInt reads an integer env var with a default.
func EnvInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func dirExists(p string) bool {
	if runtime.GOOS == "windows" {
		return false // docker-style roots never exist on Windows hosts
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
