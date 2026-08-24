package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// StreamInfo summarizes the properties that decide whether segments can be
// losslessly concatenated.
type StreamInfo struct {
	VCodec     string
	Width      int
	Height     int
	PixFmt     string
	FPS        string // raw ratio like "30/1" — compared verbatim
	ACodec     string
	SampleRate string
	Channels   int
	DurationS  float64
	Rotation   int
}

// SameConcatParams reports whether two clips can join with -c copy.
func (a StreamInfo) SameConcatParams(b StreamInfo) bool {
	return a.VCodec == b.VCodec && a.Width == b.Width && a.Height == b.Height &&
		a.PixFmt == b.PixFmt && a.FPS == b.FPS && a.ACodec == b.ACodec &&
		a.SampleRate == b.SampleRate && a.Channels == b.Channels &&
		a.Rotation == b.Rotation
}

type probeOut struct {
	Streams []struct {
		CodecType    string `json:"codec_type"`
		CodecName    string `json:"codec_name"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		PixFmt       string `json:"pix_fmt"`
		RFrameRate   string `json:"r_frame_rate"`
		SampleRate   string `json:"sample_rate"`
		Channels     int    `json:"channels"`
		SideDataList []struct {
			SideDataType string          `json:"side_data_type"`
			Rotation     json.RawMessage `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// Probe inspects a media file with ffprobe.
func Probe(ctx context.Context, ffprobePath, file string) (StreamInfo, error) {
	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error", "-print_format", "json", "-show_streams", "-show_format", file)
	out, err := cmd.Output()
	if err != nil {
		return StreamInfo{}, fmt.Errorf("ffprobe %s: %w (%s)", file, err, exitDetail(err))
	}
	var p probeOut
	if err := json.Unmarshal(out, &p); err != nil {
		return StreamInfo{}, fmt.Errorf("ffprobe json: %w", err)
	}
	var info StreamInfo
	for _, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if info.VCodec != "" {
				continue // first video stream wins
			}
			info.VCodec = s.CodecName
			info.Width, info.Height = s.Width, s.Height
			info.PixFmt = s.PixFmt
			info.FPS = s.RFrameRate
			for _, sd := range s.SideDataList {
				if strings.Contains(sd.SideDataType, "Display Matrix") && len(sd.Rotation) > 0 {
					// rotation may be int or float in ffprobe json output
					var f float64
					if json.Unmarshal(sd.Rotation, &f) == nil {
						info.Rotation = int(f)
					}
				}
			}
		case "audio":
			if info.ACodec != "" {
				continue
			}
			info.ACodec = s.CodecName
			info.SampleRate = s.SampleRate
			info.Channels = s.Channels
		}
	}
	if d, err := strconv.ParseFloat(p.Format.Duration, 64); err == nil {
		info.DurationS = d
	}
	if info.VCodec == "" {
		return info, fmt.Errorf("ffprobe %s: no video stream", file)
	}
	return info, nil
}

func exitDetail(err error) string {
	if ee, ok := err.(*exec.ExitError); ok {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}
