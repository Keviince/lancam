package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/pion/webrtc/v4"
)

type videoCodec string

const (
	codecAuto videoCodec = "auto"
	codecH264 videoCodec = "h264"
	codecHEVC videoCodec = "hevc"
	codecAV1  videoCodec = "av1"
)

var videoCodecs = [...]videoCodec{codecH264, codecHEVC, codecAV1}

func (c videoCodec) name() string {
	switch c {
	case codecHEVC:
		return "H.265 / HEVC"
	case codecAV1:
		return "AV1"
	default:
		return "H.264 / AVC"
	}
}

func (c videoCodec) mime() string {
	switch c {
	case codecHEVC:
		return webrtc.MimeTypeH265
	case codecAV1:
		return webrtc.MimeTypeAV1
	default:
		return webrtc.MimeTypeH264
	}
}

func (c videoCodec) nativeID() uintptr {
	switch c {
	case codecH264:
		return 1
	case codecHEVC:
		return 2
	case codecAV1:
		return 3
	default:
		return 0
	}
}

type codecOption struct {
	Codec     videoCodec `json:"codec"`
	Name      string     `json:"name"`
	Available bool       `json:"available"`
}

type videoOptions struct {
	Preferred videoCodec    `json:"preferred"`
	Codecs    []codecOption `json:"codecs"`
}

type preferences struct {
	mu        sync.RWMutex
	path      string
	preferred videoCodec
}

func loadPreferences(config string) (*preferences, error) {
	p := &preferences{path: filepath.Join(config, "video.json"), preferred: codecAuto}
	data, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var codec videoCodec
	if err := json.Unmarshal(data, &codec); err != nil {
		return nil, err
	}
	if codec == codecAuto || codec.nativeID() != 0 {
		p.preferred = codec
	}
	return p, nil
}

func (p *preferences) codec() videoCodec {
	if p == nil {
		return codecAuto
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.preferred
}

func (p *preferences) save(codec videoCodec) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.preferred == codec {
		return nil
	}
	if p.path != "" {
		if err := writePreference(p.path, codec); err != nil {
			return err
		}
	}
	p.preferred = codec
	return nil
}

func writePreference(path string, value any) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(value)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func registerVideoCodecs(media *webrtc.MediaEngine, codec videoCodec) error {
	var formats []string
	switch codec {
	case codecH264:
		for _, profile := range []string{"42e01f", "42001f", "4d001f", "640c1f", "42e02a", "4d002a", "640c2a", "64001f",
			"42e033", "420033", "4d0033", "640c33", "640033"} {
			formats = append(formats, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id="+profile)
		}
	case codecHEVC:
		formats = []string{"profile-id=1;tier-flag=0;level-id=153;tx-mode=SRST;sprop-max-don-diff=0", ""}
	case codecAV1:
		formats = []string{"profile=0;level-idx=13;tier=0", ""}
	default:
		return errors.New("未知视频编码")
	}
	for index, format := range formats {
		payload := webrtc.PayloadType(96 + 2*index)
		if err := media.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: codec.mime(), ClockRate: 90000, SDPFmtpLine: format},
			PayloadType:        payload,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}
		if err := media.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000,
				SDPFmtpLine: fmt.Sprintf("apt=%d", payload)},
			PayloadType: payload + 1,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}
	}
	return nil
}
