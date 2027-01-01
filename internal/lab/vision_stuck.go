package lab

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
)

// A player that walks into a wall keeps the same picture and keeps the same
// plan. When the picture barely changes for stuckLook steps, B.M.O drops the
// recent actions from the history, so the model looks again and does not copy
// them. Lumine2 must also think first.

const (
	stuckLook = 15  // 3 s of game time
	stuckDiff = 3.0 // mean change in brightness (0 to 255) that counts as none
	thumbW    = 32
	thumbH    = 18
)

type sameView struct {
	anchor []float64
	steps  int
}

// stuck says whether frame (a base64 JPEG) ends stuckLook steps that all
// looked like the first of them. A frame it cannot read counts as new.
func (v *sameView) stuck(frame string) bool {
	now := thumb(frame)
	if now == nil || len(v.anchor) != len(now) {
		v.anchor, v.steps = now, 0
		return false
	}
	sum := 0.0
	for i := range now {
		sum += max(now[i]-v.anchor[i], v.anchor[i]-now[i])
	}
	if sum/float64(len(now)) >= stuckDiff {
		v.anchor, v.steps = now, 0
		return false
	}
	if v.steps++; v.steps < stuckLook {
		return false
	}
	v.steps = 0
	return true
}

// thumb is the brightness of a small grid over the picture.
func thumb(b64 string) []float64 {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	out := make([]float64, thumbW*thumbH)
	for y := 0; y < thumbH; y++ {
		for x := 0; x < thumbW; x++ {
			sum := 0.0
			for dy := 0; dy < 4; dy++ { // 16 samples a cell
				for dx := 0; dx < 4; dx++ {
					r, g, bl, _ := img.At(b.Min.X+(x*4+dx)*b.Dx()/(thumbW*4), b.Min.Y+(y*4+dy)*b.Dy()/(thumbH*4)).RGBA()
					sum += float64(299*r+587*g+114*bl) / 1000 / 257
				}
			}
			out[y*thumbW+x] = sum / 16
		}
	}
	return out
}

// replan drops the recent actions; Lumine2 starts its next step with a
// thought (the thought rounds stay).
func (c *visionClient) replan() {
	c.turns = nil
	if !c.gs {
		c.sinceThought = lumineThinkEvery
	}
}
