package qr

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestDecodeLogoLimitsEachSide(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		ok   bool
	}{
		{64, 64, true},
		{1, maxLogoSide, true},
		{1, maxLogoSide + 1, false}, // few pixels, but still too tall
		{maxLogoSide + 1, 1, false},
	} {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, tc.w, tc.h))); err != nil {
			t.Fatalf("encode %dx%d: %v", tc.w, tc.h, err)
		}
		if _, err := DecodeLogo(buf.Bytes()); (err == nil) != tc.ok {
			t.Errorf("DecodeLogo(%dx%d) error = %v, want accepted = %v", tc.w, tc.h, err, tc.ok)
		}
	}
}
