package main

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"strconv"
	"sync"
)

const previewWidth, previewHeight = 640, 360

type previewBuffer struct {
	nv12 []byte
	rgba *image.RGBA
}

var previewBuffers = sync.Pool{New: func() any {
	return &previewBuffer{
		nv12: make([]byte, previewWidth*previewHeight*3/2),
		rgba: image.NewRGBA(image.Rect(0, 0, previewWidth, previewHeight)),
	}
}}

func (a *webApp) preview(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	slot, err := strconv.Atoi(query.Get("slot"))
	sessionID := query.Get("session")
	if err != nil || slot < 1 || slot > a.options.slots || sessionID == "" {
		http.Error(w, "无效的预览通道", http.StatusBadRequest)
		return
	}
	var previous uint64
	if after := query.Get("after"); after != "" {
		previous, err = strconv.ParseUint(after, 10, 64)
		if err != nil {
			http.Error(w, "无效的预览帧编号", http.StatusBadRequest)
			return
		}
	}
	session := a.receiver.previewSession(slot, sessionID)
	if session == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	frame := session.frames.Load()
	if frame <= previous {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	buffer := previewBuffers.Get().(*previewBuffer)
	defer previewBuffers.Put(buffer)
	available, err := a.receiver.driver.readPreview(slot, buffer.nv12)
	if err != nil {
		http.Error(w, "无法读取预览画面", http.StatusInternalServerError)
		return
	}
	if !available {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	convertPreview(buffer.rgba, buffer.nv12)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, buffer.rgba, &jpeg.Options{Quality: 80}); err != nil {
		http.Error(w, "无法生成预览画面", http.StatusInternalServerError)
		return
	}
	if a.receiver.previewSession(slot, sessionID) != session {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-LanCam-Frame", strconv.FormatUint(frame, 10))
	_, _ = w.Write(encoded.Bytes())
}

func (r *receiver) previewSession(slot int, id string) *streamSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	session := r.slots[slot-1]
	if session != nil && session.id == id {
		return session
	}
	return nil
}

// The virtual cameras use limited-range BT.709 NV12. Convert to full-range RGB for the JPEG.
func convertPreview(image *image.RGBA, nv12 []byte) {
	width, height := image.Rect.Dx(), image.Rect.Dy()
	luma, chroma := nv12[:width*height], nv12[width*height:]
	for row := 0; row < height; row++ {
		y := luma[row*width:]
		uv := chroma[row/2*width:]
		out := image.Pix[row*image.Stride:]
		for col := 0; col < width; col++ {
			yLevel := (int(y[col]) - 16) * 298
			u, v := int(uv[col&^1])-128, int(uv[col|1])-128
			i := 4 * col
			out[i] = videoByte((yLevel + 459*v + 128) >> 8)
			out[i+1] = videoByte((yLevel - 55*u - 136*v + 128) >> 8)
			out[i+2] = videoByte((yLevel + 541*u + 128) >> 8)
			out[i+3] = 255
		}
	}
}

func videoByte(value int) byte {
	return byte(max(0, min(value, 255)))
}
