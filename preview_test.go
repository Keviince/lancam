package main

import (
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPreviewRequiresAdminAndActiveSession(t *testing.T) {
	stream := &streamSession{id: "current"}
	stream.frames.Store(8)
	app := &webApp{
		options: options{slots: 1}, receiver: &receiver{slots: []*streamSession{stream}},
		panelHost: "127.0.0.1:39100", admin: "admin", invite: "mobile",
	}
	for _, tc := range []struct {
		token, query string
		want         int
	}{
		{"mobile", "slot=1&session=current", http.StatusUnauthorized},
		{"admin", "slot=2&session=current", http.StatusBadRequest},
		{"admin", "slot=1&session=expired", http.StatusNoContent},
		{"admin", "slot=1&session=current&after=8", http.StatusNoContent},
		{"admin", "slot=1&session=current&after=invalid", http.StatusBadRequest},
	} {
		req := httptest.NewRequest("GET", "http://"+app.panelHost+"/api/preview?"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		recorder := httptest.NewRecorder()
		app.panelRoutes().ServeHTTP(recorder, req)
		if recorder.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.query, recorder.Code, tc.want)
		}
	}
}

func TestPreviewLimitedRangeBlackAndWhite(t *testing.T) {
	out := image.NewRGBA(image.Rect(0, 0, 2, 2))
	convertPreview(out, []byte{16, 235, 235, 16, 128, 128})
	if got := out.RGBAAt(0, 0); got != (color.RGBA{A: 255}) {
		t.Errorf("black rendered as %#v", got)
	}
	if got := out.RGBAAt(1, 0); got != (color.RGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Errorf("white rendered as %#v", got)
	}
}
