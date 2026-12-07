package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
)

func annexB(nals ...[]byte) []byte {
	var data []byte
	for _, nal := range nals {
		data = append(data, annexBStart...)
		data = append(data, nal...)
	}
	return data
}

func TestH264RecoveryWaitsForCompleteKeyframe(t *testing.T) {
	sps, pps := []byte{0x67, 0x42, 0x01}, []byte{0x68, 0xce}
	idr, delta, partial := []byte{0x65, 0x80}, []byte{0x41, 0x80}, []byte{0x65, 0x40}
	var h annexBRecovery
	accept := func(gap uint16, marker bool, nals ...[]byte) ([]byte, bool) {
		t.Helper()
		return h.frame(&media.Sample{Data: annexB(nals...), PrevDroppedPackets: gap,
			RTPHeaders: []*rtp.Header{{Marker: marker}}})
	}
	if data, restart := accept(0, true, sps, pps, idr); len(data) == 0 || !restart {
		t.Fatal("first complete keyframe must initialize decoding")
	}
	if data, restart := accept(0, true, delta); len(data) == 0 || restart {
		t.Fatal("a complete delta frame should pass during normal streaming")
	}
	if data, _ := accept(1, true, delta); data != nil || h.synchronized {
		t.Fatal("a delta frame may reference a picture lost in the gap")
	}
	if data, _ := accept(0, true, partial); data != nil {
		t.Fatal("an IDR slice starting midway through a picture cannot recover the stream")
	}
	if data, _ := accept(0, false, idr); data != nil {
		t.Fatal("an IDR without the RTP end-of-picture marker is incomplete")
	}
	if data, restart := accept(0, true, idr); !bytes.Equal(data, annexB(sps, pps, idr)) || !restart {
		t.Fatal("a complete recovery picture should be prefixed by saved SPS/PPS")
	}
	if data, _ := h.frame(&media.Sample{RTPHeaders: []*rtp.Header{{Padding: true}}}); data != nil || !h.synchronized {
		t.Fatal("ordinary RTP padding must not interrupt decoding")
	}
}

func TestH264RTPReorderingAndMissingFragment(t *testing.T) {
	var dep h264Depacketizer
	builder := samplebuilder.New(32, &dep, 90000, samplebuilder.WithMaxTimeDelay(80*time.Millisecond),
		samplebuilder.WithRTPHeaders(true))
	push := func(seq uint16, ts uint32, marker bool, payload ...byte) {
		builder.Push(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts, Marker: marker},
			Payload: payload})
	}
	push(100, 0, false, 0x7c, 0x85, 0x80)
	push(102, 0, true, 0x7c, 0x45, 0x33)
	push(103, 3000, true, 0x41, 0x80)
	if sample := builder.Pop(); sample != nil {
		t.Fatal("completing fragment arrived before the middle fragment")
	}
	push(101, 0, false, 0x7c, 0x05, 0x22)
	sample := builder.Pop()
	if sample == nil || !bytes.Equal(sample.Data, annexB([]byte{0x65, 0x80, 0x22, 0x33})) {
		t.Fatalf("out-of-order retransmission did not restore the NAL: %+v", sample)
	}

	push(104, 6000, false, 0x7c, 0x81, 0x80)
	push(106, 6000, true, 0x7c, 0x41, 0x33)
	var flagged bool
	for seq := uint16(107); seq < 114; seq++ {
		push(seq, uint32(seq-104)*3000, true, 0x41, 0x80)
		for sample := builder.Pop(); sample != nil; sample = builder.Pop() {
			if sample.PacketTimestamp == 6000 {
				t.Fatal("a picture with a missing fragment escaped the packet buffer")
			}
			flagged = flagged || sample.PrevDroppedPackets > 0
		}
	}
	if !flagged {
		t.Fatal("the receiver did not report loss when the retransmission window closed")
	}
}

func TestH264DepacketizerRejectsMissingStartAndMalformedAggregation(t *testing.T) {
	var dep h264Depacketizer
	if _, err := dep.Unmarshal([]byte{0x7c, 0x45, 0x55}); err == nil {
		t.Fatal("a final fragment without its start was accepted")
	}
	if _, err := dep.Unmarshal([]byte{0x78, 0x00, 0x02, 0x67}); err == nil {
		t.Fatal("an aggregation with a truncated member was accepted")
	}
}
