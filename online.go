package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

const signalProtocol = "lancam.v1"

var errPhoneRelayUnsupported = errors.New("信令服务暂不支持网页转发，请更新信令服务。")

type onlineConfig struct {
	Signal string `json:"signal"`
	Key    string `json:"key"`
}

type onlineStatus struct {
	Signal  string `json:"signal"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Invite  string `json:"invite,omitempty"`
}

type onlinePairing struct {
	parent  context.Context
	path    string
	phone   http.Handler
	mu      sync.Mutex
	workers sync.WaitGroup
	cancel  context.CancelFunc
	closed  bool
	config  onlineConfig
	view    onlineStatus
}

func newOnlinePairing(ctx context.Context, path string, phone http.Handler) *onlinePairing {
	p := &onlinePairing{parent: ctx, path: path, phone: phone, view: onlineStatus{State: "off"}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p
	}
	var saved struct {
		onlineConfig
		LegacySignal string `json:"worker"`
	}
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	config := saved.onlineConfig
	if err == nil {
		if config.Signal == "" {
			config.Signal = saved.LegacySignal
		}
		config, err = validateOnline(config, onlineConfig{})
	}
	if err != nil {
		p.view.Message = "无法读取 HTTPS 配对设置，请重新保存。"
		return p
	}
	p.start(config)
	return p
}

func validateOnline(config, previous onlineConfig) (onlineConfig, error) {
	config.Signal = strings.TrimSpace(config.Signal)
	config.Key = strings.ToLower(strings.TrimSpace(config.Key))
	if config == (onlineConfig{}) {
		return config, nil
	}
	signal, err := url.Parse(config.Signal)
	if err != nil || len(config.Signal) > 500 || signal.Scheme != "https" || signal.Hostname() == "" ||
		signal.User != nil || signal.RawQuery != "" || signal.ForceQuery || strings.Contains(config.Signal, "#") ||
		(signal.Path != "" && signal.Path != "/") {
		return onlineConfig{}, errors.New("请输入信令服务的 HTTPS 地址（不含 /signal）")
	}
	signal.Path, signal.RawPath = "", ""
	config.Signal = signal.String()
	if config.Key == "" && config.Signal == previous.Signal {
		config.Key = previous.Key
	}
	if key, err := hex.DecodeString(config.Key); err != nil || len(key) != 32 {
		return onlineConfig{}, errors.New("信令密钥须为 64 位十六进制字符")
	}
	return config, nil
}

func (p *onlinePairing) status() onlineStatus {
	if p == nil {
		return onlineStatus{State: "off"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.view
}

func (p *onlinePairing) start(config onlineConfig) {
	// Configuration changes hold p.mu. Startup calls this before publishing p.
	if p.cancel != nil {
		p.cancel()
	}
	p.config = config
	p.view = onlineStatus{Signal: config.Signal, State: "off"}
	if config.Signal == "" || p.parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(p.parent)
	p.cancel = cancel
	p.view.State = "connecting"
	p.workers.Go(func() { p.connect(ctx, config) })
}

func (p *onlinePairing) close() {
	p.mu.Lock()
	p.closed = true
	if p.cancel != nil {
		p.cancel()
	}
	p.mu.Unlock()
	p.workers.Wait()
}

func (p *onlinePairing) save(config onlineConfig, disable bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if disable {
		config = onlineConfig{}
	}
	if !disable && config == (onlineConfig{}) {
		return errors.New("请填写信令服务地址和密钥")
	}
	config, err := validateOnline(config, p.config)
	if err != nil {
		return err
	}
	if p.closed || p.parent.Err() != nil {
		return errors.New("LanCam 正在退出")
	}
	if config == p.config && p.view.Message == "" {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(p.path), "online-*")
	if err != nil {
		return errors.New("无法保存 HTTPS 配对设置")
	}
	defer os.Remove(file.Name())
	if writeErr := errors.Join(json.NewEncoder(file).Encode(config), file.Close()); writeErr != nil || os.Rename(file.Name(), p.path) != nil {
		return errors.New("无法保存 HTTPS 配对设置")
	}
	p.start(config)
	return nil
}

func (a *webApp) changeOnline(w http.ResponseWriter, r *http.Request) {
	if a.online == nil {
		http.Error(w, "HTTPS 配对不可用", http.StatusServiceUnavailable)
		return
	}
	var request struct {
		onlineConfig
		Disable bool `json:"disable"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	if err := a.online.save(request.onlineConfig, request.Disable); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, a.online.status())
}

type signalMessage struct {
	Type       string          `json:"type,omitempty"`
	Peer       string          `json:"peer,omitempty"`
	ID         string          `json:"id,omitempty"`
	Path       string          `json:"path,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
	Status     int             `json:"status,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Error      string          `json:"error,omitempty"`
	PhoneRelay bool            `json:"phoneRelay,omitempty"`
	Asset      string          `json:"asset,omitempty"`
	Content    *string         `json:"content,omitempty"`
}

func (p *onlinePairing) update(ctx context.Context, state, message, invite string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() == nil {
		p.view.State, p.view.Message, p.view.Invite = state, message, invite
	}
}

func (p *onlinePairing) connect(ctx context.Context, config onlineConfig) {
	nonce := randomToken()
	digest := sha256.Sum256([]byte(nonce))
	room := base64.RawURLEncoding.EncodeToString(digest[:])
	invite := config.Signal + "/signal/" + room + "/"
	dial, err := websocket.NewConfig("wss"+strings.TrimPrefix(config.Signal, "https")+"/signal", config.Signal)
	if err != nil {
		p.update(ctx, "connecting", "信令服务网址无效。", "")
		return
	}
	dial.Protocol = []string{signalProtocol}
	dial.Header.Set("Authorization", "Bearer "+config.Key)
	dial.Header.Set("X-LanCam-Host", nonce)
	dial.Header.Set("User-Agent", "LanCam-Windows/1")
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
		ws, err := dial.DialContext(attempt)
		cancel()
		message := "信令服务连接失败，正在重试。请检查网址、证书、密钥和网络。"
		if err == nil && errors.Is(p.serve(ctx, ws, invite), errPhoneRelayUnsupported) {
			message = errPhoneRelayUnsupported.Error()
		}
		p.update(ctx, "connecting", message, "")
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (p *onlinePairing) serve(parent context.Context, ws *websocket.Conn, invite string) error {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { _ = ws.SetDeadline(time.Now()) })
	defer func() {
		cancel()
		_ = ws.SetDeadline(time.Now())
		stop()
		_ = ws.Close()
		workers.Wait()
	}()
	var writeMu sync.Mutex
	send := func(message signalMessage) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if ctx.Err() == nil && websocket.JSON.Send(ws, message) != nil {
			cancel()
		}
	}
	ws.MaxPayloadBytes = 192 << 10
	_ = ws.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready signalMessage
	if ctx.Err() != nil || websocket.JSON.Receive(ws, &ready) != nil || ready.Type != "ready" {
		return nil
	}
	if !ready.PhoneRelay {
		return errPhoneRelayUnsupported
	}
	p.update(ctx, "ready", "HTTPS 配对已就绪", invite)
	workers.Go(func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				send(signalMessage{Type: "ping"})
			}
		}
	})
	capacity := make(chan struct{}, 16)
	for {
		_ = ws.SetReadDeadline(time.Now().Add(35 * time.Second))
		var request signalMessage
		if ctx.Err() != nil || websocket.JSON.Receive(ws, &request) != nil {
			return nil
		}
		if request.ID == "" || (request.Type != "asset" && request.Peer == "") {
			continue
		}
		select {
		case capacity <- struct{}{}:
			workers.Go(func() {
				defer func() { <-capacity }()
				send(p.handle(ctx, request))
			})
		default:
			if request.Type == "asset" {
				send(signalMessage{Type: "asset-result", ID: request.ID, Status: http.StatusTooManyRequests})
			} else {
				send(signalMessage{Peer: request.Peer, ID: request.ID, Status: http.StatusTooManyRequests, Error: "配对请求太多，请稍后重试。"})
			}
		}
	}
}

func (p *onlinePairing) handle(ctx context.Context, request signalMessage) signalMessage {
	if request.Type == "asset" {
		return relayPhoneAsset(request)
	}
	result := signalMessage{Peer: request.Peer, ID: request.ID}
	var method string
	switch request.Path {
	case "/api/slots", "/api/video":
		method = http.MethodGet
	case "/api/offer", "/api/orientation", "/api/disconnect":
		method = http.MethodPost
	default:
		result.Status, result.Error = 404, "不支持此请求"
		return result
	}
	r, _ := http.NewRequestWithContext(ctx, method, request.Path, bytes.NewReader(request.Body))
	reply := &signalReply{header: make(http.Header), code: http.StatusOK}
	p.phone.ServeHTTP(reply, r)
	result.Status = reply.code
	if reply.code >= 400 {
		result.Error = strings.TrimSpace(reply.String())
	} else if json.Valid(reply.Bytes()) {
		result.Data = reply.Bytes()
	}
	return result
}

func relayPhoneAsset(request signalMessage) signalMessage {
	reply := signalMessage{Type: "asset-result", ID: request.ID, Status: http.StatusNotFound}
	switch request.Asset {
	case "phone.html", "phone.js", "signal.js", "style.css":
		if data, err := assets.ReadFile("web/" + request.Asset); err == nil {
			content := string(data)
			reply.Status, reply.Content = http.StatusOK, &content
		}
	}
	return reply
}

type signalReply struct {
	bytes.Buffer
	header http.Header
	code   int
}

func (r *signalReply) Header() http.Header  { return r.header }
func (r *signalReply) WriteHeader(code int) { r.code = code }
