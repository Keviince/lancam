package main

type orientationSettings struct {
	Rotation int  `json:"rotation"`
	Mirrored bool `json:"mirrored"`
}

const orientationMirror = 1 << 2 // Matches the frame flags in native/frames.h.

func validRotation(rotation int) bool {
	return rotation >= 0 && rotation < 360 && rotation%90 == 0
}

func (o orientationSettings) flags() uint32 {
	flags := uint32(o.Rotation / 90)
	if o.Mirrored {
		flags |= orientationMirror
	}
	return flags
}

type orientationUpdate struct {
	Rotation *int  `json:"rotation"`
	Mirrored *bool `json:"mirrored"`
}

type orientationStatus struct {
	orientationSettings
	Revision uint64 `json:"revision"`
}
