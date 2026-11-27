// Package mediainfo reads what media files say about themselves through the
// MediaInfo command-line tool (video streams, audio tracks, subtitles, tags).
package mediainfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Audio struct {
	Codec    string `json:"codec"` // AC3, EAC3, DTS, DTS-HD.MA, TrueHD, AAC, FLAC…
	Channels int    `json:"channels"`
	Layout   string `json:"layout"` // 5.1, 7.1, 2.0
	Atmos    bool   `json:"atmos"`
	Language string `json:"language"`
	French   bool   `json:"french"`
	Variant  string `json:"variant"` // VFF, VFQ… for French tracks
	Bitrate  int    `json:"bitrate"` // kb/s
	Lossless bool   `json:"lossless"`
	Title    string `json:"title"`
}

type Subtitle struct {
	Language   string `json:"language"`
	Format     string `json:"format"`
	Forced     bool   `json:"forced"`
	SDH        bool   `json:"sdh"`
	FullFrench bool   `json:"full_french"`
}

// Music holds the tags and stream facts of an audio file.
type Music struct {
	Artist     string  `json:"artist"`
	Album      string  `json:"album"`
	Year       string  `json:"year"`
	Track      int     `json:"track"`
	Title      string  `json:"title"`
	Codec      string  `json:"codec"` // MP3, FLAC, AAC, ALAC, WAV…
	Bitrate    int     `json:"bitrate"`
	Constant   bool    `json:"constant"`
	SampleRate int     `json:"sample_rate"`
	Bits       int     `json:"bits"`
	Lossless   bool    `json:"lossless"`
	Duration   float64 `json:"duration"`
}

type Facts struct {
	Container    string     `json:"container"`
	Duration     float64    `json:"duration"` // seconds
	Resolution   string     `json:"resolution"`
	Width        int        `json:"width"`
	Height       int        `json:"height"`
	VideoCodec   string     `json:"video_codec"` // AVC, HEVC, AV1, VC1, MPEG2, XVID
	VideoBitrate int        `json:"video_bitrate"`
	Encoder      string     `json:"encoder"`     // x264 / x265 when the stream says so
	GPUEncoder   string     `json:"gpu_encoder"` // NVENC, QSV, AMF
	HDR10        bool       `json:"hdr10"`
	HDR10Plus    bool       `json:"hdr10plus"`
	DVProfile    int        `json:"dv_profile"`
	HLG          bool       `json:"hlg"`
	Audio        []Audio    `json:"audio"`
	Subtitles    []Subtitle `json:"subtitles"`
	Music        *Music     `json:"music,omitempty"`
	Text         string     `json:"text"` // MediaInfo's own text report
}

// Available reports whether the mediainfo command is installed.
func Available() bool {
	_, err := exec.LookPath("mediainfo")
	return err == nil
}

var ErrMissing = errors.New("MediaInfo n'est pas installé")

// Read inspects one file.
func Read(ctx context.Context, path string) (*Facts, error) {
	if !Available() {
		return nil, ErrMissing
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// non-ASCII paths ("Rêveurs") need a UTF-8 locale, or MediaInfo reads nothing
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "mediainfo", args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "LANG=C.UTF-8")
		return cmd.Output()
	}
	out, err := run("--Output=JSON", path)
	if err != nil {
		return nil, fmt.Errorf("mediainfo %s: %w", filepath.Base(path), err)
	}
	f, err := Parse(out)
	if err != nil {
		return nil, err
	}
	text, err := run(path)
	if err == nil {
		f.Text = WithFileName(string(text), filepath.Base(path))
	}
	return f, nil
}

type track map[string]any

func (t track) s(k string) string {
	switch v := t[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func (t track) i(k string) int {
	s := t.s(k)
	if s == "" {
		return 0
	}
	if j := strings.IndexAny(s, " /"); j > 0 {
		s = s[:j]
	}
	f, _ := strconv.ParseFloat(s, 64)
	return int(f)
}

func (t track) f(k string) float64 {
	f, _ := strconv.ParseFloat(t.s(k), 64)
	return f
}

// Parse reads MediaInfo's JSON output.
func Parse(data []byte) (*Facts, error) {
	if strings.Contains(string(data), `"media":null`) {
		return nil, errors.New("MediaInfo ne reconnaît pas ce fichier")
	}
	var doc struct {
		Media struct {
			Track []track `json:"track"`
		} `json:"media"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("sortie MediaInfo illisible: %w", err)
	}
	f := &Facts{}
	var general track
	videoSeen := false
	for _, t := range doc.Media.Track {
		switch t.s("@type") {
		case "General":
			general = t
			f.Container = t.s("Format")
			f.Duration = t.f("Duration")
		case "Video":
			if videoSeen {
				continue
			}
			videoSeen = true
			f.Width, f.Height = t.i("Width"), t.i("Height")
			f.Resolution = resolution(f.Width, f.Height)
			f.VideoCodec = videoCodec(t.s("Format"), t.s("CodecID"))
			f.VideoBitrate = t.i("BitRate") / 1000
			if f.VideoBitrate == 0 {
				f.VideoBitrate = t.i("BitRate_Nominal") / 1000
			}
			lib := strings.ToLower(t.s("Encoded_Library_Name") + " " + t.s("Encoded_Library"))
			switch {
			case strings.Contains(lib, "x264"):
				f.Encoder = "x264"
			case strings.Contains(lib, "x265"):
				f.Encoder = "x265"
			}
			enc := strings.ToUpper(lib + " " + t.s("Encoded_Library_Settings"))
			for _, g := range []string{"NVENC", "QSV", "AMF"} {
				if strings.Contains(enc, g) {
					f.GPUEncoder = g
				}
			}
			hdr := t.s("HDR_Format") + " " + t.s("HDR_Format_Compatibility")
			f.HDR10 = strings.Contains(hdr, "2086") || strings.Contains(hdr, "HDR10")
			f.HDR10Plus = strings.Contains(hdr, "2094 App 4") || strings.Contains(hdr, "HDR10+")
			if strings.Contains(hdr, "Dolby Vision") {
				f.DVProfile = 5
				if m := regexp.MustCompile(`\.0?(\d+)`).FindStringSubmatch(t.s("HDR_Format_Profile")); m != nil {
					f.DVProfile, _ = strconv.Atoi(m[1])
				}
			}
			f.HLG = strings.Contains(t.s("transfer_characteristics"), "HLG")
		case "Audio":
			a := audioTrack(t)
			f.Audio = append(f.Audio, a)
			if f.Music == nil && !videoSeen {
				f.Music = music(general, t)
			}
		case "Text":
			title := strings.ToLower(t.s("Title"))
			s := Subtitle{Language: t.s("Language"), Format: t.s("Format"),
				Forced: t.s("Forced") == "Yes" || strings.Contains(title, "forc"),
				SDH:    strings.Contains(title, "sdh") || strings.Contains(title, "malentend")}
			s.FullFrench = isFrench(s.Language) && !s.Forced
			f.Subtitles = append(f.Subtitles, s)
		}
	}
	if videoSeen {
		f.Music = nil
	}
	if general == nil {
		return nil, errors.New("MediaInfo n'a rien reconnu")
	}
	return f, nil
}

func resolution(w, h int) string {
	switch {
	case w >= 3200 || h >= 1700:
		return "2160p"
	case w >= 1800 || h >= 1000:
		return "1080p"
	case w >= 1200 || h >= 700:
		return "720p"
	case w > 0:
		return "SD"
	}
	return ""
}

func videoCodec(format, codecID string) string {
	switch strings.ToUpper(format) {
	case "AVC":
		return "AVC"
	case "HEVC":
		return "HEVC"
	case "AV1":
		return "AV1"
	case "VC-1":
		return "VC1"
	case "MPEG VIDEO":
		return "MPEG2"
	case "MPEG-4 VISUAL":
		if strings.Contains(strings.ToUpper(codecID), "XVID") {
			return "XVID"
		}
		return "XVID"
	}
	return strings.ToUpper(format)
}

var variantRe = regexp.MustCompile(`(?i)\b(VFF|VFQ|VFI|VFB|VOF|TRUEFRENCH)\b`)

func audioTrack(t track) Audio {
	commercial := t.s("Format_Commercial_IfAny")
	features := t.s("Format_AdditionalFeatures")
	a := Audio{Channels: t.i("Channels"), Language: t.s("Language"), Bitrate: t.i("BitRate") / 1000, Title: t.s("Title")}
	switch format := strings.ToUpper(t.s("Format")); {
	case format == "AC-3":
		a.Codec = "AC3"
	case format == "E-AC-3":
		a.Codec = "EAC3"
	case format == "MLP FBA":
		a.Codec, a.Lossless = "TrueHD", true
	case format == "DTS":
		a.Codec = "DTS"
		if strings.Contains(commercial, "Master Audio") || strings.Contains(features, "XLL") {
			a.Codec, a.Lossless = "DTS-HD.MA", true
		} else if strings.Contains(commercial, "High Resolution") {
			a.Codec = "DTS-HD.HRA"
		}
	case format == "FLAC":
		a.Codec, a.Lossless = "FLAC", true
	case format == "PCM":
		a.Codec, a.Lossless = "LPCM", true
	case format == "OPUS":
		a.Codec = "OPUS"
	case format == "MPEG AUDIO":
		a.Codec = "MP3"
	default:
		a.Codec = strings.ReplaceAll(format, "-", "")
	}
	a.Atmos = strings.Contains(commercial, "Atmos") || strings.Contains(features, "JOC") || strings.Contains(features, "16-ch")
	layout := t.s("ChannelLayout")
	switch {
	case a.Channels <= 0:
	case strings.Contains(layout, "LFE"):
		a.Layout = fmt.Sprintf("%d.1", a.Channels-1)
	default:
		a.Layout = fmt.Sprintf("%d.0", a.Channels)
	}
	a.French = isFrench(a.Language)
	if a.French {
		a.Variant = "VFF"
		if strings.EqualFold(a.Language, "fr-CA") {
			a.Variant = "VFQ"
		}
		if m := variantRe.FindStringSubmatch(a.Title); m != nil {
			a.Variant = strings.ToUpper(m[1])
			if a.Variant == "TRUEFRENCH" {
				a.Variant = "VFF"
			}
		}
	}
	return a
}

func music(general, t track) *Music {
	m := &Music{Bitrate: t.i("BitRate") / 1000, Constant: t.s("BitRate_Mode") == "CBR", SampleRate: t.i("SamplingRate"),
		Bits: t.i("BitDepth"), Lossless: t.s("Compression_Mode") == "Lossless", Duration: t.f("Duration")}
	switch f := strings.ToUpper(t.s("Format")); f {
	case "MPEG AUDIO":
		m.Codec = "MP3"
	case "PCM":
		m.Codec, m.Lossless = "WAV", true
	case "ALAC":
		m.Codec, m.Lossless = "ALAC", true
	case "FLAC":
		m.Codec, m.Lossless = "FLAC", true
	case "WAVPACK":
		m.Codec, m.Lossless = "WV", true
	default:
		m.Codec = f
	}
	if general != nil {
		m.Artist = general.s("Performer")
		if m.Artist == "" {
			m.Artist = general.s("Album_Performer")
		}
		m.Album = general.s("Album")
		m.Title = general.s("Title")
		m.Track = general.i("Track_Position")
		if y := general.s("Recorded_Date"); len(y) >= 4 {
			m.Year = y[:4]
		}
		if m.Duration == 0 {
			m.Duration = general.f("Duration")
		}
	}
	return m
}

func isFrench(lang string) bool {
	l := strings.ToLower(lang)
	return l == "fr" || strings.HasPrefix(l, "fr-") || l == "fre" || l == "fra" || l == "french"
}

var completeName = regexp.MustCompile(`(?m)^(Complete name\s*:\s*).*$`)

// WithFileName shows a report under another file name (the torrent's) and
// never the local folder path.
func WithFileName(text, name string) string {
	return completeName.ReplaceAllString(text, "${1}"+strings.ReplaceAll(name, "$", "$$"))
}
