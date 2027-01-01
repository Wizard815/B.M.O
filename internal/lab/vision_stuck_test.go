package lab

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestLab_VisionReplansWhenThePictureStaysTheSame(t *testing.T) {
	frame := func(grey uint8) string {
		img := image.NewGray(image.Rect(0, 0, 64, 36))
		for y := 0; y < 36; y++ {
			for x := 0; x < 64; x++ {
				img.SetGray(x, y, color.Gray{grey})
			}
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, nil); err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(b.Bytes())
	}
	var v sameView
	v.stuck(frame(100))
	for i := 1; i < stuckLook; i++ {
		if v.stuck(frame(101)) {
			t.Fatalf("stuck after %d steps", i)
		}
	}
	if !v.stuck(frame(101)) {
		t.Fatal("not stuck after the same picture for stuckLook steps")
	}
	for i := range 2 * stuckLook {
		if v.stuck(frame(uint8(20 + i%2*100))) {
			t.Fatal("a changing picture is not stuck")
		}
	}
	c := &visionClient{turns: []map[string]any{{}}, past: []map[string]any{{}}, asked: true, mode: "adaptive"}
	c.replan()
	if !c.forceThought() || len(c.turns) != 0 || len(c.past) != 1 {
		t.Fatalf("replan: turns=%d past=%d", len(c.turns), len(c.past))
	}
}
