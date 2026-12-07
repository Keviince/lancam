package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
)

var errSlotBusy = errors.New("这个通道正在使用，请选择其他通道")

type receiver struct {
	apis    map[videoCodec]*webrtc.API
	mux     ice.UDPMux
	driver  *cameraDLL
	mu      sync.Mutex
	slots   []*streamSession
	closing bool
	workers sync.WaitGroup
}

type streamSession struct {
	id, label     string
	codec         videoCodec
	peer          *webrtc.PeerConnection
	tracks        chan *webrtc.TrackRemote
	done          chan struct{}
	stopOnce      sync.Once
	frames, bytes atomic.Uint64
	lastFrame     atomic.Int64
	dimensions    atomic.Uint64
	recovering    atomic.Bool
	orientation   atomic.Uint32
	view          orientationStatus // Guarded by receiver.mu.
}

type slotStatus struct {
	Slot        int                `json:"slot"`
	State       string             `json:"state"`
	Label       string             `json:"label,omitempty"`
	Width       uint32             `json:"width,omitempty"`
	Height      uint32             `json:"height,omitempty"`
	Frames      uint64             `json:"frames"`
	Bytes       uint64             `json:"bytes"`
	Session     string             `json:"session,omitempty"`
	Codec       videoCodec         `json:"codec,omitempty"`
	Orientation *orientationStatus `json:"orientation,omitempty"`
}

func newReceiver(socket net.PacketConn, allowed []net.IP, count int, driver *cameraDLL) (*receiver, error) {
	mux := webrtc.NewICEUDPMux(nil, socket)
	var settings webrtc.SettingEngine
	settings.SetICEUDPMux(mux)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetLite(true)
	settings.SetIPFilter(func(ip net.IP) bool {
		for _, candidate := range allowed {
			if candidate.Equal(ip) {
				return true
			}
		}
		return false
	})
	settings.SetICETimeouts(4*time.Second, 8*time.Second, 2*time.Second)
	apis := make(map[videoCodec]*webrtc.API, len(videoCodecs))
	for _, codec := range videoCodecs {
		if err := driver.checkCodec(codec); err != nil {
			log.Print(err)
			continue
		}
		var media webrtc.MediaEngine
		if err := registerVideoCodecs(&media, codec); err != nil {
			mux.Close()
			return nil, err
		}
		// Allow browsers to keep device orientation in RTP metadata instead of
		// rotating the encoded pixels. Only the user's angle is applied below.
		if err := media.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: "urn:3gpp:video-orientation"},
			webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverDirectionRecvonly); err != nil {
			mux.Close()
			return nil, err
		}
		var interceptors interceptor.Registry
		if err := webrtc.RegisterDefaultInterceptorsWithOptions(&media, &interceptors,
			webrtc.WithNackGeneratorOptions(nack.GeneratorInterval(15*time.Millisecond), nack.GeneratorMaxNacksPerPacket(3))); err != nil {
			mux.Close()
			return nil, err
		}
		apis[codec] = webrtc.NewAPI(webrtc.WithMediaEngine(&media), webrtc.WithSettingEngine(settings),
			webrtc.WithInterceptorRegistry(&interceptors))
	}
	if len(apis) == 0 {
		mux.Close()
		return nil, errors.New("Windows 没有找到可用的视频解码器。Windows 11 N 需要系统的媒体功能包。")
	}
	return &receiver{
		driver: driver, mux: mux, slots: make([]*streamSession, count), apis: apis,
	}, nil
}

func (r *receiver) status() []slotStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := make([]slotStatus, len(r.slots))
	for i, s := range r.slots {
		item := slotStatus{Slot: i + 1, State: "empty"}
		if s != nil {
			item.State = "connecting"
			if last := s.lastFrame.Load(); last != 0 {
				item.State = "live"
				if time.Since(time.Unix(0, last)) > 2*time.Second {
					item.State = "waiting"
				}
			}
			if s.recovering.Load() {
				item.State = "recovering"
			}
			dimensions := s.dimensions.Load()
			item.Label, item.Width, item.Height, item.Codec = s.label, uint32(dimensions>>32), uint32(dimensions), s.codec
			item.Bytes, item.Frames, item.Session = s.bytes.Load(), s.frames.Load(), s.id
			view := s.view
			item.Orientation = &view
		}
		status[i] = item
	}
	return status
}

func (r *receiver) disconnect(slot int, session string) bool {
	r.mu.Lock()
	s := r.slots[slot-1]
	r.mu.Unlock()
	if s == nil || s.id != session {
		return false
	}
	s.stop()
	return true
}

func (r *receiver) syncOrientation(slot int, session string, update orientationUpdate) (orientationStatus, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.slots[slot-1]
	if s == nil || s.id != session {
		return orientationStatus{}, false
	}
	settings := s.view.orientationSettings
	if update.Rotation != nil {
		settings.Rotation = *update.Rotation
	}
	if update.Mirrored != nil {
		settings.Mirrored = *update.Mirrored
	}
	if settings != s.view.orientationSettings {
		s.view.orientationSettings = settings
		s.view.Revision++
		s.orientation.Store(settings.flags())
	}
	return s.view, true
}

func (r *receiver) closeAll() {
	r.mu.Lock()
	r.closing = true
	sessions := append([]*streamSession(nil), r.slots...)
	r.mu.Unlock()
	for _, s := range sessions {
		if s != nil {
			s.stop()
		}
	}
	r.workers.Wait()
	r.mux.Close()
}

func (s *streamSession) stop() {
	s.stopOnce.Do(func() {
		close(s.done)
		// Closing can dispatch state callbacks, so do it outside those callbacks.
		go s.peer.Close()
	})
}

func (r *receiver) negotiate(ctx context.Context, slot int, label, offer string, codec videoCodec, orientation orientationSettings) (string, string, error) {
	var description sdp.SessionDescription
	if err := description.UnmarshalString(offer); err != nil ||
		len(description.MediaDescriptions) != 1 || description.MediaDescriptions[0].MediaName.Media != "video" {
		return "", "", errors.New("会话必须包含一路视频")
	}
	api := r.apis[codec]
	if api == nil {
		return "", "", fmt.Errorf("Windows 当前无法解码 %s", codec.name())
	}
	peer, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", "", err
	}
	session := &streamSession{
		id: randomToken(), label: label, peer: peer, codec: codec,
		tracks: make(chan *webrtc.TrackRemote, 1), done: make(chan struct{}),
		view: orientationStatus{orientationSettings: orientation},
	}
	session.orientation.Store(orientation.flags())
	peer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.EqualFold(track.Codec().MimeType, codec.mime()) {
			return
		}
		select {
		case session.tracks <- track:
		case <-session.done:
		default:
		}
	})
	peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			session.stop()
		}
	})
	r.mu.Lock()
	if r.closing || r.slots[slot-1] != nil {
		r.mu.Unlock()
		session.stop()
		return "", "", errSlotBusy
	}
	r.slots[slot-1] = session
	r.workers.Add(1)
	r.mu.Unlock()
	go r.runStream(slot, session)

	answer, err := negotiateAnswer(ctx, peer, offer, codec)
	if err != nil {
		session.stop()
		return "", "", err
	}
	return session.id, answer, nil
}

func negotiateAnswer(ctx context.Context, peer *webrtc.PeerConnection, offer string, codec videoCodec) (string, error) {
	if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return "", fmt.Errorf("读取视频提议失败：%w", err)
	}
	transceivers := peer.GetTransceivers()
	if len(transceivers) != 1 || len(transceivers[0].Receiver().GetParameters().Codecs) == 0 {
		return "", fmt.Errorf("当前浏览器未提供可用的 %s 编码", codec.name())
	}
	answer, err := peer.CreateAnswer(nil)
	if err != nil {
		return "", err
	}
	gathered := webrtc.GatheringCompletePromise(peer)
	if err := peer.SetLocalDescription(answer); err != nil {
		return "", err
	}
	select {
	case <-gathered:
		return peer.LocalDescription().SDP, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *receiver) runStream(slot int, s *streamSession) {
	defer r.workers.Done()
	defer func() {
		s.stop()
		r.mu.Lock()
		r.slots[slot-1] = nil
		r.mu.Unlock()
	}()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case track := <-s.tracks:
		if err := r.receive(slot, s, track); err != nil {
			log.Printf("LanCam %02d (%s): %v", slot, s.label, err)
		}
	case <-timer.C:
	case <-s.done:
	}
}

func (r *receiver) receive(slot int, s *streamSession, track *webrtc.TrackRemote) error {
	// The Media Foundation decoder and its COM apartment stay on one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	decoder, err := r.driver.openDecoder(slot, s.codec)
	if err != nil {
		return err
	}
	defer r.driver.close.Call(decoder)
	depacketizer, recovery := streamCodec(s.codec)
	builder := samplebuilder.New(4096, depacketizer, track.Codec().ClockRate,
		samplebuilder.WithMaxTimeDelay(120*time.Millisecond), samplebuilder.WithRTPHeaders(true))
	var lastPLI time.Time
	requestKeyframe := func() {
		if time.Since(lastPLI) >= 250*time.Millisecond {
			_ = s.peer.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(track.SSRC())}})
			lastPLI = time.Now()
		}
	}
	requestKeyframe()
	var firstTimestamp uint32
	var gotTimestamp bool
	lastDecoded := time.Now()
	for {
		_ = track.SetReadDeadline(time.Now().Add(12 * time.Second))
		packet, _, err := track.ReadRTP()
		if err != nil {
			return nil
		}
		select {
		case <-s.done:
			return nil
		default:
		}
		if time.Since(lastDecoded) > 10*time.Second {
			return fmt.Errorf("未收到可解码的 %s 画面", s.codec.name())
		}
		s.bytes.Add(uint64(len(packet.Payload)))
		builder.Push(packet)
		for {
			sample := builder.Pop()
			if depacketizer.takeFault() {
				recovery.lose()
				s.recovering.Store(true)
			}
			if sample == nil {
				break
			}
			data, restart := recovery.frame(sample)
			if len(data) == 0 {
				continue
			}
			if restart {
				if err := r.driver.resetDecoder(decoder); err != nil {
					return err
				}
			}
			if !gotTimestamp {
				firstTimestamp, gotTimestamp = sample.PacketTimestamp, true
			}
			stamp := uint64(sample.PacketTimestamp-firstTimestamp) * 1000 / 9
			width, height, err := r.driver.decodeFrame(decoder, data, stamp, s.orientation.Load())
			if err != nil {
				recovery.lose()
				s.recovering.Store(true)
				continue
			}
			if width != 0 {
				lastDecoded = time.Now()
				s.recovering.Store(false)
				s.dimensions.Store(uint64(width)<<32 | uint64(height))
				s.frames.Add(1)
				s.lastFrame.Store(lastDecoded.UnixNano())
			}
		}
		if recovery.waiting() {
			if s.frames.Load() != 0 {
				s.recovering.Store(true)
			}
			requestKeyframe()
		}
	}
}
