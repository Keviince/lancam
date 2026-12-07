package main

import (
	"bytes"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/rtp/codecs/av1/obu"
	"github.com/pion/webrtc/v4/pkg/media"
)

type streamDepacketizer interface {
	rtp.Depacketizer
	takeFault() bool
}

type streamRecovery interface {
	frame(*media.Sample) ([]byte, bool)
	lose()
	waiting() bool
}

func streamCodec(codec videoCodec) (streamDepacketizer, streamRecovery) {
	switch codec {
	case codecHEVC:
		return &hevcDepacketizer{}, &annexBRecovery{hevc: true}
	case codecAV1:
		return &av1Depacketizer{}, &av1Recovery{}
	default:
		return &h264Depacketizer{}, &annexBRecovery{}
	}
}

type hevcDepacketizer struct {
	packet   codecs.H265Depacketizer
	fragment uint32
	bad      bool
}

func (d *hevcDepacketizer) takeFault() bool {
	bad := d.bad
	d.bad = false
	return bad
}

func (d *hevcDepacketizer) IsPartitionHead(payload []byte) bool {
	d.packet = codecs.H265Depacketizer{}
	d.fragment = 0
	return len(payload) == 0 || d.packet.IsPartitionHead(payload)
}

func (d *hevcDepacketizer) IsPartitionTail(marker bool, payload []byte) bool {
	if marker && len(payload) >= 3 && payload[0]>>1&63 == 49 && payload[2]&0x40 == 0 {
		d.bad = true
	}
	return marker
}

func (d *hevcDepacketizer) Unmarshal(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	if !d.valid(payload) {
		d.bad = true
		return nil, errIncompleteNAL
	}
	data, err := d.packet.Unmarshal(payload)
	if err != nil {
		d.bad = true
	}
	return data, err
}

func (d *hevcDepacketizer) valid(payload []byte) bool {
	if len(payload) < 3 || payload[0]&0x80 != 0 || payload[1]&7 == 0 {
		return false
	}
	kind := payload[0] >> 1 & 63
	if kind != 49 {
		// Standard single NAL and aggregation packets, without interleaved DONL.
		return kind <= 48 && d.fragment == 0
	}
	flags := payload[2]
	signature := uint32(payload[0]&1)<<14 | uint32(payload[1])<<6 | uint32(flags&63)
	if flags&63 >= 48 || len(payload) < 4 {
		return false
	}
	if flags&0x80 != 0 {
		if d.fragment != 0 || flags&0x40 != 0 {
			return false
		}
		d.fragment = signature
		return true
	}
	if d.fragment != signature {
		return false
	}
	if flags&0x40 != 0 {
		d.fragment = 0
	}
	return true
}

type av1Depacketizer struct {
	packet codecs.AV1Depacketizer
	bad    bool
}

func (d *av1Depacketizer) takeFault() bool {
	bad := d.bad
	d.bad = false
	return bad
}

func (d *av1Depacketizer) IsPartitionHead(payload []byte) bool {
	d.packet = codecs.AV1Depacketizer{}
	return len(payload) == 0 || d.packet.IsPartitionHead(payload)
}

func (d *av1Depacketizer) IsPartitionTail(marker bool, payload []byte) bool {
	if marker && len(payload) != 0 && payload[0]&0x40 != 0 {
		d.bad = true
	}
	return marker
}

func (d *av1Depacketizer) Unmarshal(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	if (payload[0]&0x80 != 0) != d.packet.Y {
		d.bad = true
		return nil, errIncompleteNAL
	}
	result, err := d.packet.Unmarshal(payload)
	if err != nil {
		d.bad = true
	}
	return result, err
}

type av1Recovery struct {
	syncState
	sequence []byte
	reduced  bool
}

func (a *av1Recovery) frame(sample *media.Sample) ([]byte, bool) {
	if !a.complete(sample) {
		return nil, false
	}
	var key, gotFrame, newSequence bool
	for remaining := sample.Data; len(remaining) != 0; {
		start := remaining
		header, err := obu.ParseOBUHeader(remaining)
		if err != nil || !header.HasSizeField {
			a.lose()
			return nil, false
		}
		remaining = remaining[header.Size():]
		size, length, err := obu.ReadLeb128(remaining)
		if err != nil || length > uint(len(remaining)) || size > uint(len(remaining))-length {
			a.lose()
			return nil, false
		}
		payload := remaining[length : length+size]
		remaining = remaining[length+size:]
		switch header.Type {
		case obu.OBUSequenceHeader:
			if len(payload) == 0 {
				a.lose()
				return nil, false
			}
			a.sequence = bytes.Clone(start[:len(start)-len(remaining)])
			a.reduced = payload[0]&0x08 != 0
			newSequence = true
		case obu.OBUFrame, obu.OBUFrameHeader:
			if !gotFrame && len(payload) != 0 {
				gotFrame = true
				// show_existing_frame=0, frame_type=KEY_FRAME, show_frame=1.
				key = a.reduced || payload[0]&0xf0 == 0x10
			}
		}
	}
	if !gotFrame {
		return nil, false
	}
	if !a.waiting() {
		return sample.Data, false
	}
	if !key || len(a.sequence) == 0 {
		return nil, false
	}
	a.synchronized = true
	if newSequence {
		return sample.Data, true
	}
	return append(bytes.Clone(a.sequence), sample.Data...), true
}
