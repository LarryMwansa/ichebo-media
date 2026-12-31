package hls

import (
	"fmt"
	"strings"
)

// Profile describes one quality variant for the master manifest.
type Profile struct {
	Name      string
	Width     int
	Height    int
	Bandwidth int // bits per second
}

// StandardProfiles returns the default Ichebo Media quality profiles ordered highest to lowest.
func StandardProfiles() []Profile {
	return []Profile{
		{Name: "1080p", Width: 1920, Height: 1080, Bandwidth: 4_000_000},
		{Name: "720p", Width: 1280, Height: 720, Bandwidth: 2_000_000},
		{Name: "480p", Width: 854, Height: 480, Bandwidth: 1_000_000},
		{Name: "360p", Width: 640, Height: 360, Bandwidth: 600_000},
		{Name: "audio", Width: 0, Height: 0, Bandwidth: 128_000},
	}
}

// videoCodecs is what every picture level is encoded as: H.264 High and AAC-LC. High@4.0 is declared as a ceiling for all levels.
const videoCodecs = "avc1.640028,mp4a.40.2"

// BuildMasterManifest constructs an HLS master playlist (.m3u8) from the given profiles.
// Profiles must be ordered highest to lowest bandwidth.
//
// An audio-only level is left out whenever there is a picture level. A player that
// finds itself on a slow connection would otherwise drop to it and give sound with no
// picture. It is written only for a recording that has no picture at all.
func BuildMasterManifest(profiles []Profile) string {
	hasPicture := false
	for _, p := range profiles {
		if p.Name != "audio" {
			hasPicture = true
		}
	}
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	sb.WriteString("#EXT-X-VERSION:3\n\n")
	for _, p := range profiles {
		switch {
		case p.Name == "audio" && hasPicture:
			continue
		case p.Name == "audio":
			sb.WriteString(fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS=\"mp4a.40.2\"\n", p.Bandwidth))
		default:
			sb.WriteString(fmt.Sprintf(
				"#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s\"\n",
				p.Bandwidth, p.Width, p.Height, videoCodecs,
			))
		}
		sb.WriteString(p.Name + "/index.m3u8\n\n")
	}
	return sb.String()
}
