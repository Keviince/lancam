package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrientationFlags(t *testing.T) {
	for i, angle := range []int{0, 90, 180, 270} {
		if !validRotation(angle) || (orientationSettings{Rotation: angle}).flags() != uint32(i) ||
			(orientationSettings{Rotation: angle, Mirrored: true}).flags() != uint32(i)|orientationMirror {
			t.Errorf("unexpected frame flags for %d degrees", angle)
		}
	}
}

func TestLiveOrientationSync(t *testing.T) {
	current := &streamSession{id: "current"}
	app := &webApp{
		options: options{slots: 1}, receiver: &receiver{slots: []*streamSession{current}},
		invite: "invite", admin: "admin", panelHost: "example.com",
	}
	phone, panel := app.phoneRoutes(), app.panelRoutes()
	send := func(route http.Handler, session, token, update string, wantCode int) orientationStatus {
		t.Helper()
		body := fmt.Sprintf(`{"slot":1,"session":%q%s}`, session, update)
		req := httptest.NewRequest("POST", "/api/orientation", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		route.ServeHTTP(response, req)
		if response.Code != wantCode {
			t.Fatalf("response %d, want %d: %s", response.Code, wantCode, response.Body)
		}
		var status orientationStatus
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
		}
		return status
	}
	const mirror = `,"orientation":{"mirrored":true}`
	const rotate = `,"orientation":{"rotation":270}`
	if got := send(panel, "current", "admin", mirror, http.StatusOK); !got.Mirrored || got.Revision != 1 {
		t.Fatalf("desktop mirror did not apply: %+v", got)
	}
	if got := send(phone, "current", "invite", "", http.StatusOK); !got.Mirrored || got.Revision != 1 {
		t.Fatalf("phone did not receive desktop mirror: %+v", got)
	}
	want := orientationStatus{orientationSettings{Rotation: 270, Mirrored: true}, 2}
	if got := send(phone, "current", "invite", rotate, http.StatusOK); got != want {
		t.Fatalf("phone rotation overwrote desktop mirror: %+v", got)
	}
	if got := app.receiver.status()[0].Orientation; got == nil || *got != want {
		t.Fatalf("desktop did not receive the phone update: %+v", got)
	}
	send(phone, "old", "invite", mirror, http.StatusNotFound)
	send(phone, "current", "invite", `,"orientation":{"rotation":45}`, http.StatusBadRequest)
	send(panel, "current", "invite", mirror, http.StatusUnauthorized)
	if current.orientation.Load() != 3|orientationMirror {
		t.Fatal("invalid updates changed the camera frame flags")
	}
	const unmirror = `{"slot":1,"session":"current","orientation":{"mirrored":false}}`
	pairing := &onlinePairing{phone: app.phoneAPI()}
	reply := pairing.handle(context.Background(), signalMessage{Path: "/api/orientation", Body: json.RawMessage(unmirror)})
	var relayed orientationStatus
	if reply.Status != http.StatusOK || json.Unmarshal(reply.Data, &relayed) != nil || relayed.Mirrored ||
		relayed.Rotation != 270 || relayed.Revision != 3 || current.orientation.Load() != 3 {
		t.Fatalf("HTTPS pairing mirror update failed: %+v, %+v", reply, relayed)
	}
}
