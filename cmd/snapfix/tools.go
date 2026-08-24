package main

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/tools"
)

func toolsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tools",
		Short: "Show external tool status (exiftool, ffmpeg) and GPU encoder availability",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := contextOf(cmd)
			p := tools.Detect(config.Load().ToolsDir())

			show := func(name, path string) {
				if path == "" {
					fmt.Printf("%-9s MISSING — install with: %s\n", name, tools.InstallHint(name))
					return
				}
				fmt.Printf("%-9s %s (%s)\n", name, path, toolVersion(name, path))
			}
			show(tools.ExifTool, p.ExifTool)
			show(tools.FFmpeg, p.FFmpeg)
			show(tools.FFprobe, p.FFprobe)

			if p.FFmpeg != "" {
				fmt.Print("gpu       ")
				if hw := tools.ProbeHWAccel(ctx, p.FFmpeg, ""); hw != nil {
					fmt.Printf("%s (%s), %d concurrent sessions by default\n",
						hw.Vendor, hw.Encoder, hw.DefaultSessions)
				} else {
					fmt.Println("none detected — encoding will use the CPU")
				}
			}
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Download missing tools (ffmpeg, exiftool) into snapfix's data directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.Load()
			return tools.ProvisionMissing(contextOf(cmd), cfg.ToolsDir(), func(msg string) {
				fmt.Println(msg)
			})
		},
	})
	return cmd
}

func toolVersion(name, path string) string {
	var args []string
	switch name {
	case tools.ExifTool:
		args = []string{"-ver"}
	default:
		args = []string{"-version"}
	}
	out, err := exec.Command(path, args...).Output()
	if err != nil {
		return "version unknown"
	}
	first := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	if len(first) > 60 {
		first = first[:60]
	}
	return first
}
