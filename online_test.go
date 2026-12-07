package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnlineConfigSignalAddress(t *testing.T) {
	key := strings.Repeat("a", 64)
	config, err := validateOnline(onlineConfig{Signal: "https://signal.example.com/", Key: key}, onlineConfig{})
	if err != nil || config.Signal != "https://signal.example.com" {
		t.Fatalf("signaling address: %q, %v", config.Signal, err)
	}
	reuse, err := validateOnline(onlineConfig{Signal: config.Signal}, config)
	if err != nil || reuse.Key != key {
		t.Fatalf("expected existing key for the same signaling endpoint: %v", err)
	}
	for _, address := range []string{"https://signal.example.net/", "https://signal.example.com/signal"} {
		if _, err := validateOnline(onlineConfig{Signal: address}, config); err == nil {
			t.Errorf("unexpectedly accepted %q", address)
		}
	}
}

func TestReadLegacySignalConfig(t *testing.T) {
	key := strings.Repeat("a", 64)
	path := filepath.Join(t.TempDir(), "online.json")
	data := `{"page":"https://phone.example.com","worker":"https://signal.example.com/","key":"` + key + `"}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pairing := newOnlinePairing(ctx, path, nil)
	defer pairing.close()
	if pairing.config.Signal != "https://signal.example.com" || pairing.config.Key != key {
		t.Fatalf("legacy signal configuration did not load: %s", pairing.status().Message)
	}
}

func TestRelayEmbeddedPhoneAssets(t *testing.T) {
	for _, name := range []string{"phone.html", "phone.js", "signal.js", "style.css"} {
		expected, err := assets.ReadFile("web/" + name)
		if err != nil {
			t.Fatal(err)
		}
		reply := relayPhoneAsset(signalMessage{Type: "asset", ID: "request", Asset: name})
		if reply.Type != "asset-result" || reply.ID != "request" || reply.Status != http.StatusOK ||
			reply.Content == nil || *reply.Content != string(expected) {
			t.Errorf("unexpected relay response for %s", name)
		}
	}
	for _, name := range []string{"panel.html", "setup.html", "../online.json"} {
		reply := relayPhoneAsset(signalMessage{Asset: name})
		if reply.Status != http.StatusNotFound || reply.Content != nil {
			t.Errorf("relayed a non-phone asset %q", name)
		}
	}
}

func TestHTTPSQRCodeWhenLocalPairingUnavailable(t *testing.T) {
	app := &webApp{
		localPairError: "本地备用配对无法打开端口",
		online: &onlinePairing{view: onlineStatus{
			State: "ready", Invite: "https://signal.example.com/signal/" + strings.Repeat("a", 43) + "/",
		}},
	}
	for _, test := range []struct {
		query string
		code  int
	}{
		{"?online=1", http.StatusOK},
		{"?ip=192.168.1.50&setup=1", http.StatusServiceUnavailable},
	} {
		response := httptest.NewRecorder()
		app.qr(response, httptest.NewRequest(http.MethodGet, "/api/qr"+test.query, nil))
		if response.Code != test.code {
			t.Errorf("QR %s returned %d, want %d", test.query, response.Code, test.code)
		}
		if test.code == http.StatusOK && response.Header().Get("Content-Type") != "image/png" {
			t.Error("HTTPS pairing QR is missing")
		}
	}
}
