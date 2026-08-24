package meta

import (
	"fmt"
	"math"
	"time"
)

// Target describes one output file's desired metadata.
type Target struct {
	CaptureUTC time.Time
	// DateOnly: only the capture DATE is trustworthy (degraded matches).
	// Time-of-day tags and timezone offsets are then left unwritten.
	DateOnly bool
	Lat, Lon float64
	HasGPS   bool
	Local    *time.Location // resolved local tz; nil behaves as UTC
}

const (
	exifTimeLayout  = "2006:01:02 15:04:05"
	keysDateLayout  = "2006:01:02 15:04:05-07:00"
	exifOffsetLayout = "-07:00"
)

func (t Target) local() time.Time {
	loc := t.Local
	if loc == nil {
		loc = time.UTC
	}
	return t.CaptureUTC.In(loc)
}

// commonArgs are shared by every write: -m tolerate minor issues, -P
// preserve file times (we set them explicitly later), overwrite in place
// (the file is already a temp copy).
func commonArgs() []string {
	return []string{"-m", "-P", "-overwrite_original"}
}

// ImageArgs builds the exiftool invocation for a photo (JPEG/PNG/WebP).
// EXIF datetime tags are LOCAL time; OffsetTime* tags carry the UTC offset.
func ImageArgs(t Target, path string) []string {
	args := commonArgs()
	local := t.local()
	stamp := local.Format(exifTimeLayout)
	args = append(args,
		"-EXIF:DateTimeOriginal="+stamp,
		"-EXIF:CreateDate="+stamp,
		"-EXIF:ModifyDate="+stamp,
		// XMP mirrors help non-EXIF-aware consumers (and PNG/WebP readers).
		"-XMP:DateCreated="+stamp,
	)
	if !t.DateOnly {
		off := local.Format(exifOffsetLayout)
		args = append(args,
			"-EXIF:OffsetTimeOriginal="+off,
			"-EXIF:OffsetTimeDigitized="+off,
			"-EXIF:OffsetTime="+off,
		)
	}
	if t.HasGPS {
		args = append(args,
			fmt.Sprintf("-GPSLatitude=%.6f", math.Abs(t.Lat)),
			"-GPSLatitudeRef="+ref(t.Lat, "N", "S"),
			fmt.Sprintf("-GPSLongitude=%.6f", math.Abs(t.Lon)),
			"-GPSLongitudeRef="+ref(t.Lon, "E", "W"),
		)
	}
	return append(args, path)
}

// VideoArgs builds the exiftool invocation for an MP4/MOV.
//
// Verified consumer behavior this encodes:
//   - QuickTime:CreateDate must be written as UTC → -api QuickTimeUTC=1.
//   - Keys:CreationDate (with offset) is what Apple Photos treats as the
//     authoritative local time; the Keys: group prefix is MANDATORY — a bare
//     tag lands in ItemList, which Apple Photos ignores.
//   - GPS goes to Keys:GPSCoordinates (Apple+Google on .mp4) AND
//     UserData:GPSCoordinates (©xyz; Google, Immich, .mov consumers).
func VideoArgs(t Target, path string) []string {
	args := append(commonArgs(), "-api", "QuickTimeUTC=1")
	// The explicit +00:00 offset makes exiftool store exactly this UTC
	// instant regardless of the machine's timezone; without it the value
	// would be interpreted as local time.
	utcStamp := t.CaptureUTC.UTC().Format(exifTimeLayout) + "+00:00"
	args = append(args,
		"-QuickTime:CreateDate="+utcStamp,
		"-QuickTime:ModifyDate="+utcStamp,
	)
	if !t.DateOnly {
		args = append(args, "-Keys:CreationDate="+t.local().Format(keysDateLayout))
	}
	if t.HasGPS {
		coords := fmt.Sprintf("%.6f, %.6f", t.Lat, t.Lon)
		args = append(args,
			"-Keys:GPSCoordinates="+coords,
			"-UserData:GPSCoordinates="+coords,
		)
	}
	return append(args, path)
}

func ref(v float64, pos, neg string) string {
	if v < 0 {
		return neg
	}
	return pos
}
