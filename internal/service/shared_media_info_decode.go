package service

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ShukeBta/MediaStationGo/internal/model"
)

const maxSharedMediaInfoBytes = 2 << 20

type mediaInfoTechnical struct {
	LocalTechnicalMetadata
	Container string
	BitRate   int64
}

type sizedMediaInfo struct {
	Size      int64
	Technical mediaInfoTechnical
}

func metadataFromEmbyMediaInfo(body []byte) (*LocalMetadata, error) {
	var records []embyMediaInfoRecord
	if err := json.Unmarshal(body, &records); err != nil {
		return nil, fmt.Errorf("媒体信息 JSON 无效: %w", err)
	}
	if len(records) != 1 {
		return nil, errors.New("媒体信息必须恰好包含一个文件来源")
	}
	size := records[0].MediaSourceInfo.Size
	technical, err := parseEmbyMediaInfo(body, size)
	if err != nil {
		return nil, err
	}
	return &LocalMetadata{MediaInfo: &sizedMediaInfo{Size: size, Technical: technical}}, nil
}

type embyMediaInfoRecord struct {
	MediaSourceInfo struct {
		Size         int64
		Container    string
		RunTimeTicks int64
		Bitrate      int64
		MediaStreams []struct {
			Type             string
			Codec            string
			Width            int
			Height           int
			BitDepth         int
			BitRate          int64
			AverageFrameRate float64
			RealFrameRate    float64
			VideoRange       string
			VideoRangeType   string
			Profile          string
			Channels         int
			ChannelLayout    string
			SampleRate       int
			IsExternal       bool
		}
	}
}

// parseEmbyMediaInfo accepts one source only. Paths, IDs, subtitles, chapters
// and playback preferences are deliberately absent from the decoded type.
func parseEmbyMediaInfo(body []byte, expectedSize int64) (mediaInfoTechnical, error) {
	var records []embyMediaInfoRecord
	if err := json.Unmarshal(body, &records); err != nil {
		return mediaInfoTechnical{}, fmt.Errorf("媒体信息 JSON 无效: %w", err)
	}
	if len(records) != 1 {
		return mediaInfoTechnical{}, errors.New("媒体信息必须恰好包含一个文件来源")
	}
	src := records[0].MediaSourceInfo
	if expectedSize <= 0 || src.Size != expectedSize {
		return mediaInfoTechnical{}, errors.New("媒体信息文件大小不匹配，未复用")
	}
	if src.RunTimeTicks < 0 || src.Bitrate < 0 {
		return mediaInfoTechnical{}, errors.New("媒体信息包含负数技术字段")
	}
	result := mediaInfoTechnical{Container: strings.ToLower(strings.TrimSpace(src.Container)), BitRate: src.Bitrate}
	result.DurationSec = int(src.RunTimeTicks / 10_000_000)
	video, audio := false, false
	for _, stream := range src.MediaStreams {
		if stream.IsExternal {
			continue
		}
		if stream.Width < 0 || stream.Height < 0 || stream.BitDepth < 0 || stream.BitRate < 0 || stream.AverageFrameRate < 0 || stream.RealFrameRate < 0 || stream.Channels < 0 || stream.SampleRate < 0 {
			return mediaInfoTechnical{}, errors.New("媒体流包含负数技术字段")
		}
		switch strings.ToLower(stream.Type) {
		case "video":
			if video || strings.EqualFold(stream.Codec, "mjpeg") || strings.EqualFold(stream.Codec, "png") {
				continue
			}
			video = true
			result.VideoCodec = strings.ToLower(strings.TrimSpace(stream.Codec))
			result.Width, result.Height, result.VideoBitDepth = stream.Width, stream.Height, stream.BitDepth
			result.VideoBitRate, result.VideoProfile = stream.BitRate, stream.Profile
			result.FrameRate = stream.AverageFrameRate
			if result.FrameRate == 0 {
				result.FrameRate = stream.RealFrameRate
			}
			result.VideoRange = stream.VideoRangeType
			if result.VideoRange == "" {
				result.VideoRange = stream.VideoRange
			}
		case "audio":
			if audio {
				continue
			}
			audio = true
			result.AudioCodec = strings.ToLower(strings.TrimSpace(stream.Codec))
			result.AudioBitRate, result.AudioChannels = stream.BitRate, stream.Channels
			result.AudioChannelLayout, result.AudioSampleRate = stream.ChannelLayout, stream.SampleRate
		}
	}
	if !video || (result.VideoCodec == "" && result.Width == 0 && result.Height == 0) {
		return mediaInfoTechnical{}, errors.New("媒体信息缺少可用视频流")
	}
	if len(result.Container) > 128 || len(result.VideoCodec) > 32 || len(result.AudioCodec) > 32 || len(result.VideoProfile) > 64 || len(result.VideoRange) > 32 || len(result.AudioChannelLayout) > 64 {
		return mediaInfoTechnical{}, errors.New("媒体技术字符串超出字段长度限制")
	}
	return result, nil
}

func decodeSharedMediaInfo(encoded string, size int64) (mediaInfoTechnical, error) {
	if len(encoded) > maxSharedMediaInfoBytes {
		return mediaInfoTechnical{}, errors.New("共享媒体信息编码超出大小限制")
	}
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return mediaInfoTechnical{}, errors.New("共享媒体信息 base64 无效")
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return mediaInfoTechnical{}, errors.New("共享媒体信息 gzip 无效")
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, maxSharedMediaInfoBytes+1))
	if err != nil {
		return mediaInfoTechnical{}, fmt.Errorf("共享媒体信息解压失败: %w", err)
	}
	if len(body) > maxSharedMediaInfoBytes {
		return mediaInfoTechnical{}, errors.New("共享媒体信息解压超出大小限制")
	}
	return parseEmbyMediaInfo(body, size)
}

func technicalFromMedia(m model.Media) mediaInfoTechnical {
	return mediaInfoTechnical{LocalTechnicalMetadata: LocalTechnicalMetadata{
		DurationSec: m.DurationSec, Width: m.Width, Height: m.Height,
		VideoCodec: m.VideoCodec, AudioCodec: m.AudioCodec, VideoBitRate: m.VideoBitRate,
		FrameRate: m.FrameRate, VideoProfile: m.VideoProfile, VideoRange: m.VideoRange,
		VideoBitDepth: m.VideoBitDepth, AudioBitRate: m.AudioBitRate, AudioChannels: m.AudioChannels,
		AudioChannelLayout: m.AudioChannelLayout, AudioSampleRate: m.AudioSampleRate,
	}, Container: m.Container, BitRate: m.BitRate}
}

func fillMediaInfo(m *model.Media, technical mediaInfoTechnical) bool {
	before := technicalFromMedia(*m)
	fillMissingLocalTechnicalMetadata(m, technical.LocalTechnicalMetadata)
	if m.Container == "" {
		m.Container = technical.Container
	}
	if m.BitRate == 0 {
		m.BitRate = technical.BitRate
	}
	return before != technicalFromMedia(*m)
}

func mediaInfoUpdates(m model.Media) map[string]any {
	return map[string]any{
		"duration_sec": m.DurationSec, "width": m.Width, "height": m.Height,
		"video_codec": m.VideoCodec, "audio_codec": m.AudioCodec, "container": m.Container,
		"bit_rate": m.BitRate, "video_bit_rate": m.VideoBitRate, "frame_rate": m.FrameRate,
		"video_profile": m.VideoProfile, "video_range": m.VideoRange, "video_bit_depth": m.VideoBitDepth,
		"audio_bit_rate": m.AudioBitRate, "audio_channels": m.AudioChannels,
		"audio_channel_layout": m.AudioChannelLayout, "audio_sample_rate": m.AudioSampleRate,
	}
}
