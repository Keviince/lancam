package main

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4/pkg/media"
)

func marked(data []byte, loss uint16) *media.Sample {
	return &media.Sample{Data: data, PrevDroppedPackets: loss, RTPHeaders: []*rtp.Header{{Marker: true}}}
}

func TestHEVCRecoversWithParameterSets(t *testing.T) {
	vps, sps, pps := []byte{64, 1, 0x80}, []byte{66, 1, 0x80}, []byte{68, 1, 0x80}
	idr, delta := []byte{38, 1, 0x80}, []byte{2, 1, 0x80}
	var h = annexBRecovery{hevc: true}
	if data, start := h.frame(marked(annexB(vps, sps, pps, idr), 0)); !start || len(data) == 0 {
		t.Fatal("a complete HEVC IDR must start decoding")
	}
	if data, _ := h.frame(marked(annexB(delta), 1)); data != nil {
		t.Fatal("the missing reference picture requires a new HEVC random access point")
	}
	data, restart := h.frame(marked(annexB(idr), 0))
	if !restart || !bytes.Equal(data, annexB(vps, sps, pps, idr)) {
		t.Fatal("recovery must restore HEVC VPS, SPS and PPS")
	}

	var packet hevcDepacketizer
	start := []byte{98, 1, 0x93, 0x80, 0x44}
	end := []byte{98, 1, 0x53, 0x12}
	if !packet.IsPartitionHead(start) || !packet.IsPartitionTail(true, end) {
		t.Fatal("RFC 7798 fragments must expose the picture boundary")
	}
	if data, err := packet.Unmarshal(start); err != nil || len(data) != 0 {
		t.Fatalf("first fragment should be buffered: %x %v", data, err)
	}
	if data, err := packet.Unmarshal(end); err != nil || !bytes.Equal(data, annexB([]byte{38, 1, 0x80, 0x44, 0x12})) {
		t.Fatalf("unexpected reconstructed HEVC NAL: %x %v", data, err)
	}
	if _, err := packet.Unmarshal(end); err == nil {
		t.Fatal("last HEVC fragment by itself should be rejected")
	}
}

func TestAV1RecoversWithSequenceHeader(t *testing.T) {
	sequence := []byte{0x0a, 0x01, 0x00}
	key := []byte{0x32, 0x01, 0x10}
	inter := []byte{0x32, 0x01, 0x30}
	var recovery av1Recovery
	data, restart := recovery.frame(marked(append(bytes.Clone(sequence), key...), 0))
	if !restart || !bytes.Equal(data, append(bytes.Clone(sequence), key...)) {
		t.Fatal("first AV1 temporal unit must start at a displayed keyframe")
	}
	if data, _ := recovery.frame(marked(inter, 1)); data != nil {
		t.Fatal("an AV1 inter frame must wait after a gap")
	}
	if data, restart = recovery.frame(marked(key, 0)); !restart || !bytes.Equal(data, append(bytes.Clone(sequence), key...)) {
		t.Fatal("AV1 recovery should restore the last sequence header")
	}
}

func TestCodecPreferencePersists(t *testing.T) {
	config := t.TempDir()
	prefs, err := loadPreferences(config)
	if err != nil || prefs.codec() != codecAuto {
		t.Fatalf("initial codec: %v", err)
	}
	if err := prefs.save(codecHEVC); err != nil {
		t.Fatal(err)
	}
	if err := prefs.save(codecAV1); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadPreferences(config)
	if err != nil || reloaded.codec() != codecAV1 {
		t.Fatalf("saved codec was not loaded: %v", err)
	}
}
