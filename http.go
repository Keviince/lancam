package main

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
)

type webApp struct {
	options                  options
	receiver                 *receiver
	root                     []byte
	fingerprint              string
	localPairError           string
	endpoints                []endpoint
	panelHost, admin, invite string
	stop                     context.CancelFunc
	preferences              *preferences
	slotPreference           *slotPreference
	online                   *onlinePairing
}

func (a *webApp) panelRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", serveAsset("panel.html"))
	mux.HandleFunc("GET /style.css", serveAsset("style.css"))
	mux.HandleFunc("GET /panel.js", serveAsset("panel.js"))
	mux.HandleFunc("GET /api/panel", a.authorize(a.admin, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"endpoints": a.endpoints, "invite": a.invite, "https": a.options.https, "setup": a.options.setup,
			"udp": a.options.udp, "fingerprint": a.fingerprint, "slots": a.receiver.status(),
			"localPairError": a.localPairError,
			"video":          a.videoOptions(),
			"online":         a.online.status(),
			"savedSlotCount": a.slotPreference.savedCount(),
			"maxSlots":       maxSlots,
			"slotsOverride":  a.options.slotsOverride,
		})
	}))
	mux.HandleFunc("POST /api/video", a.authorize(a.admin, a.changeCodec))
	mux.HandleFunc("POST /api/slot-count", a.authorize(a.admin, a.changeSlotCount))
	mux.HandleFunc("GET /api/qr", a.authorize(a.admin, a.qr))
	mux.HandleFunc("POST /api/online", a.authorize(a.admin, a.changeOnline))
	mux.HandleFunc("GET /api/preview", a.authorize(a.admin, a.preview))
	mux.HandleFunc("POST /api/orientation", a.authorize(a.admin, a.syncOrientation))
	mux.HandleFunc("POST /api/disconnect", a.authorize(a.admin, a.disconnect))
	mux.HandleFunc("POST /api/exit", a.authorize(a.admin, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		a.stop()
	}))
	return secureHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != a.panelHost {
			http.Error(w, "Invalid host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}), false)
}

func (a *webApp) changeSlotCount(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Count int `json:"count"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if request.Count < 1 || request.Count > maxSlots {
		http.Error(w, "虚拟摄像头数量必须在 1 到 8 之间", http.StatusBadRequest)
		return
	}
	if err := checkCameraRegistration(request.Count); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := a.slotPreference.save(request.Count); err != nil {
		http.Error(w, "无法保存通道数："+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *webApp) phoneRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", serveAsset("phone.html"))
	mux.HandleFunc("GET /style.css", serveAsset("style.css"))
	mux.HandleFunc("GET /phone.js", serveAsset("phone.js"))
	mux.HandleFunc("GET /signal.js", serveAsset("signal.js"))
	mux.HandleFunc("/api/", a.authorize(a.invite, a.phoneAPI().ServeHTTP))
	return secureHeaders(mux, true)
}

func (a *webApp) phoneAPI() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/slots", func(w http.ResponseWriter, _ *http.Request) {
		status := a.receiver.status()
		for i := range status {
			status[i].Session, status[i].Label = "", ""
			status[i].Orientation = nil
		}
		writeJSON(w, status)
	})
	mux.HandleFunc("GET /api/video", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, a.videoOptions())
	})
	mux.HandleFunc("POST /api/offer", a.offer)
	mux.HandleFunc("POST /api/orientation", a.syncOrientation)
	mux.HandleFunc("POST /api/disconnect", a.disconnect)
	return mux
}

func (a *webApp) videoOptions() videoOptions {
	pref := a.preferences.codec()
	if pref != codecAuto && a.receiver.apis[pref] == nil {
		pref = codecAuto
	}
	result := videoOptions{Preferred: pref}
	for _, codec := range videoCodecs {
		result.Codecs = append(result.Codecs, codecOption{Codec: codec, Name: codec.name(), Available: a.receiver.apis[codec] != nil})
	}
	return result
}

func (a *webApp) changeCodec(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Codec videoCodec `json:"codec"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if request.Codec != codecAuto && a.receiver.apis[request.Codec] == nil {
		http.Error(w, "Windows 当前缺少这种编码的可用解码器", http.StatusBadRequest)
		return
	}
	if a.preferences == nil {
		http.Error(w, "无法访问编码偏好设置", http.StatusInternalServerError)
		return
	}
	if err := a.preferences.save(request.Codec); err != nil {
		http.Error(w, "无法保存编码设置："+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, a.videoOptions())
}

func (a *webApp) setupRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", serveAsset("setup.html"))
	mux.HandleFunc("GET /style.css", serveAsset("style.css"))
	mux.HandleFunc("GET /setup.js", serveAsset("setup.js"))
	mux.HandleFunc("GET /LanCam-CA.cer", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="LanCam-CA.cer"`)
		_, _ = w.Write(a.root)
	})
	mux.HandleFunc("GET /LanCam.mobileconfig", a.appleProfile)
	mux.HandleFunc("GET /api/setup", func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if !a.hasIP(host) && host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "请使用电脑控制台显示的局域网地址", http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]string{
			"origin":      "https://" + net.JoinHostPort(host, strconv.Itoa(a.options.https)),
			"fingerprint": a.fingerprint,
		})
	})
	return secureHeaders(mux, false)
}

func (a *webApp) appleProfile(w http.ResponseWriter, _ *http.Request) {
	profileID := uuid.NewSHA1(uuid.NameSpaceOID, a.root)
	certificateID := uuid.NewSHA1(profileID, []byte("LanCam certificate"))
	w.Header().Set("Content-Type", "application/x-apple-aspen-config")
	w.Header().Set("Content-Disposition", `attachment; filename="LanCam.mobileconfig"`)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>PayloadType</key><string>Configuration</string>
<key>PayloadVersion</key><integer>1</integer>
<key>PayloadIdentifier</key><string>local.lancam.%[1]s</string>
<key>PayloadUUID</key><string>%[1]s</string>
<key>PayloadDisplayName</key><string>LanCam Local CA</string>
<key>PayloadContent</key><array><dict>
<key>PayloadType</key><string>com.apple.security.root</string>
<key>PayloadVersion</key><integer>1</integer>
<key>PayloadIdentifier</key><string>local.lancam.%[1]s.ca</string>
<key>PayloadUUID</key><string>%[2]s</string>
<key>PayloadDisplayName</key><string>LanCam Local CA</string>
<key>PayloadCertificateFileName</key><string>LanCam-CA.cer</string>
<key>PayloadContent</key><data>%[3]s</data>
</dict></array>
</dict></plist>`, profileID, certificateID, base64.StdEncoding.EncodeToString(a.root))
}

func (a *webApp) authorize(token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "邀请链接无效或已过期，请从电脑控制台重新打开", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func secureHeaders(handler http.Handler, camera bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; media-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		policy := "microphone=(), camera=()"
		if camera {
			policy = "microphone=(), camera=(self)"
		}
		w.Header().Set("Permissions-Policy", policy)
		handler.ServeHTTP(w, r)
	})
}

func serveAsset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/"+name)
	}
}

func (a *webApp) hasIP(ip string) bool {
	for _, e := range a.endpoints {
		if e.IP == ip {
			return true
		}
	}
	return false
}

func (a *webApp) qr(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("online") == "1" {
		if link := a.online.status().Invite; link != "" {
			writeQR(w, link)
		} else {
			http.Error(w, "HTTPS 配对暂不可用", http.StatusServiceUnavailable)
		}
		return
	}
	if a.localPairError != "" {
		http.Error(w, a.localPairError, http.StatusServiceUnavailable)
		return
	}
	ip := r.URL.Query().Get("ip")
	if !a.hasIP(ip) {
		http.Error(w, "无效的局域网地址", http.StatusBadRequest)
		return
	}
	scheme, port := "https://", a.options.https
	if r.URL.Query().Get("setup") == "1" {
		scheme, port = "http://", a.options.setup
	}
	writeQR(w, scheme+net.JoinHostPort(ip, strconv.Itoa(port))+"/#"+a.invite)
}

func writeQR(w http.ResponseWriter, link string) {
	png, err := qrcode.Encode(link, qrcode.Medium, 256)
	if err != nil {
		http.Error(w, "二维码生成失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func (a *webApp) offer(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Slot        int                 `json:"slot"`
		Label       string              `json:"label"`
		SDP         string              `json:"sdp"`
		Codec       videoCodec          `json:"codec"`
		Orientation orientationSettings `json:"orientation"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if request.Slot < 1 || request.Slot > a.options.slots || request.SDP == "" {
		http.Error(w, "请选择有效通道并提供视频会话", http.StatusBadRequest)
		return
	}
	if !validRotation(request.Orientation.Rotation) {
		http.Error(w, "画面旋转只能选择 0°、90°、180° 或 270°", http.StatusBadRequest)
		return
	}
	if request.Codec == "" {
		request.Codec = codecH264
	}
	preferred := a.preferences.codec()
	if a.receiver.apis[preferred] != nil && request.Codec != preferred {
		http.Error(w, "电脑端已切换编码，请重新打开共享", http.StatusConflict)
		return
	}
	label := []rune(strings.TrimSpace(request.Label))
	if len(label) > 48 {
		label = label[:48]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	session, answer, err := a.receiver.negotiate(ctx, request.Slot, string(label), request.SDP, request.Codec, request.Orientation)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errSlotBusy) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, map[string]any{"type": "answer", "sdp": answer, "session": session, "orientationSync": true})
}

func (a *webApp) syncOrientation(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Slot        int               `json:"slot"`
		Session     string            `json:"session"`
		Orientation orientationUpdate `json:"orientation"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if request.Slot < 1 || request.Slot > a.options.slots || request.Session == "" ||
		(request.Orientation.Rotation != nil && !validRotation(*request.Orientation.Rotation)) {
		http.Error(w, "画面方向或通道无效", http.StatusBadRequest)
		return
	}
	status, ok := a.receiver.syncOrientation(request.Slot, request.Session, request.Orientation)
	if !ok {
		http.Error(w, "这个会话已结束", http.StatusNotFound)
		return
	}
	writeJSON(w, status)
}

func (a *webApp) disconnect(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Slot    int    `json:"slot"`
		Session string `json:"session"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if request.Slot < 1 || request.Slot > a.options.slots ||
		!a.receiver.disconnect(request.Slot, request.Session) {
		http.Error(w, "这个会话已结束", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(data)
}

func readJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := decoder.Decode(target); err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "请求格式无效", http.StatusBadRequest)
		return false
	}
	return true
}
