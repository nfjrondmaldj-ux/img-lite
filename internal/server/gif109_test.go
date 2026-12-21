package server

import (
	"encoding/json"
	"img-lite/internal/model"
	"testing"
)

func TestGIFProfile(t *testing.T) {
	for _, x := range []struct {
		f, w  int
		valid bool
	}{{0, 0, true}, {300, 100000000, true}, {301, 1, false}, {1, 100000001, false}, {111, 0, false}, {1, 1, true}} {
		var c model.ImageResources
		c = balanced
		raw, _ := json.Marshal(map[string]int{"gif_frames": x.f, "gif_work": x.w})
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if validResources(c) != x.valid {
			t.Errorf("validation: %v", x)
		}
		if !x.valid {
			continue
		}
		l := imageLimits(c)
		if x.f == 0 {
			x.f = 100
			x.w = 24000000
		}
		if l.MaxGIFFrames != x.f || int(l.MaxGIFWork) != x.w {
			t.Errorf("limits: %v => %v", x, l)
		}
	}
}
