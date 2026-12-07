package main

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4/pkg/media"
)

var annexBStart = []byte{0, 0, 0, 1}
var errIncompleteNAL = errors.New("incomplete or malformed H.264 NAL unit")

// SampleBuilder handles RTP ordering. Validate fragmentation before feeding
// Pion's NAL depacketizer, whose FU buffer otherwise persists across samples.
type h264Depacketizer struct {
	packet    codecs.H264Packet
	fragment  byte
	malformed bool
}

func (d *h264Depacketizer) takeFault() bool {
	bad := d.malformed
	d.malformed = false
	return bad
}

func (d *h264Depacketizer) IsPartitionHead(payload []byte) bool {
	d.packet = codecs.H264Packet{}
	d.fragment = 0
	return len(payload) == 0 || d.packet.IsPartitionHead(payload)
}

func (d *h264Depacketizer) IsPartitionTail(marker bool, payload []byte) bool {
	if marker && len(payload) >= 2 && payload[0]&31 == 28 && payload[1]&0x40 == 0 {
		d.malformed = true
	}
	return marker
}

func (d *h264Depacketizer) Unmarshal(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, nil // RTP padding occupies sequence numbers but has no NAL bytes.
	}
	if !d.valid(payload) {
		d.malformed = true
		return nil, errIncompleteNAL
	}
	data, err := d.packet.Unmarshal(payload)
	if err != nil {
		d.malformed = true
	}
	return data, err
}

func (d *h264Depacketizer) valid(payload []byte) bool {
	if len(payload) == 0 || payload[0]&0x80 != 0 {
		return false
	}
	kind := payload[0] & 31
	if kind == 28 {
		if len(payload) < 2 {
			return false
		}
		header := payload[1]
		unit := header & 31
		if unit == 0 || unit >= 24 || header&0x20 != 0 {
			return false
		}
		signature := payload[0]&0x60 | unit
		if header&0x80 != 0 {
			if d.fragment != 0 || header&0x40 != 0 {
				return false
			}
			d.fragment = signature
			return true
		}
		if d.fragment != signature {
			return false
		}
		if header&0x40 != 0 {
			d.fragment = 0
		}
		return true
	}
	if d.fragment != 0 {
		return false
	}
	if kind != 24 {
		return kind >= 1 && kind <= 23
	}
	if len(payload) < 4 {
		return false
	}
	payload = payload[1:]
	for len(payload) >= 2 {
		size := int(binary.BigEndian.Uint16(payload))
		payload = payload[2:]
		if size == 0 || size > len(payload) || payload[0]&0x80 != 0 {
			return false
		}
		unit := payload[0] & 31
		if unit == 0 || unit >= 24 {
			return false
		}
		payload = payload[size:]
	}
	return len(payload) == 0
}

type syncState struct {
	synchronized bool
}

func (s *syncState) lose()         { s.synchronized = false }
func (s *syncState) waiting() bool { return !s.synchronized }

func (s *syncState) complete(sample *media.Sample) bool {
	if sample.PrevDroppedPackets != 0 {
		s.lose()
	}
	headers := sample.RTPHeaders
	if len(sample.Data) == 0 && len(headers) != 0 {
		paddingOnly := true
		for _, head := range headers {
			paddingOnly = paddingOnly && head.Padding
		}
		if paddingOnly {
			return false
		}
	}
	if len(headers) == 0 || !headers[len(headers)-1].Marker ||
		len(sample.Data) == 0 || len(sample.Data) > 8<<20 {
		s.lose()
		return false
	}
	return true
}

type annexBRecovery struct {
	syncState
	hevc          bool
	vps, sps, pps []byte
}

func (h *annexBRecovery) frame(sample *media.Sample) (data []byte, restart bool) {
	if !h.complete(sample) {
		return nil, false
	}
	if !bytes.HasPrefix(sample.Data, annexBStart) {
		h.lose()
		return nil, false
	}
	var vps, sps, pps []byte
	firstSlice := -1
	var startsPicture bool
	left := sample.Data[len(annexBStart):]
	for len(left) != 0 {
		var nal []byte
		nal, left, _ = bytes.Cut(left, annexBStart)
		if len(nal) < 2 || nal[0]&0x80 != 0 || (h.hevc && len(nal) < 3) {
			h.lose()
			return nil, false
		}
		if h.hevc {
			kind := int(nal[0]>>1) & 63
			switch kind {
			case 32:
				vps = nal
			case 33:
				sps = nal
			case 34:
				pps = nal
			default:
				if kind <= 31 && firstSlice == -1 {
					firstSlice, startsPicture = kind, nal[2]&0x80 != 0
				}
			}
		} else {
			switch kind := int(nal[0] & 31); kind {
			case 1, 2, 3, 4, 5:
				if firstSlice == -1 {
					// first_mb_in_slice is unsigned Exp-Golomb. A leading 1 encodes zero.
					firstSlice, startsPicture = kind, nal[1]&0x80 != 0
				}
			case 7:
				sps = nal
			case 8:
				pps = nal
			}
		}
	}
	if len(vps) != 0 {
		h.vps = bytes.Clone(vps)
	}
	if len(sps) != 0 {
		h.sps = bytes.Clone(sps)
	}
	if len(pps) != 0 {
		h.pps = bytes.Clone(pps)
	}
	if firstSlice == -1 {
		return nil, false
	}
	if !startsPicture {
		h.lose()
		return nil, false
	}
	if h.synchronized {
		return sample.Data, false
	}
	randomAccess := firstSlice == 5
	if h.hevc {
		randomAccess = firstSlice >= 16 && firstSlice <= 21 && len(h.vps) != 0
	}
	if !randomAccess || len(h.sps) == 0 || len(h.pps) == 0 {
		return nil, false
	}
	h.synchronized = true
	if len(sps) != 0 && len(pps) != 0 && (!h.hevc || len(vps) != 0) {
		return sample.Data, true
	}
	// Browsers can send parameter sets separately from the recovery picture.
	data = make([]byte, 0, len(h.vps)+len(h.sps)+len(h.pps)+3*len(annexBStart)+len(sample.Data))
	for _, parameterSet := range [][]byte{h.vps, h.sps, h.pps} {
		if len(parameterSet) != 0 {
			data = append(data, annexBStart...)
			data = append(data, parameterSet...)
		}
	}
	return append(data, sample.Data...), true
}
