package preview

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// pcmStream builds 8 kHz mono s16le samples: one second is a square wave at
// amp(second) (a linear RMS of the same value), so a test can describe a film
// in seconds without a fixture.
func pcmStream(seconds, rate int, amp func(second int) float64) []byte {
	out := make([]byte, 0, seconds*rate*2)
	for s := 0; s < seconds; s++ {
		a := int16(amp(s) * 32767)
		for i := 0; i < rate; i++ {
			if i%2 == 1 {
				a = -a
			}
			var b [2]byte
			binary.LittleEndian.PutUint16(b[:], uint16(a))
			out = append(out, b[:]...)
		}
	}
	return out
}

// TestActivityPrefersTransientsAndAvoidsSilence: a window over the active
// stretch scores above a window that is mostly silent, and the top candidate
// lands in the active stretch.
func TestActivityPrefersTransientsAndAvoidsSilence(t *testing.T) {
	// 1000 s: the first 300 s silent, the rest alternating loud/silent seconds.
	rms := make([]float64, 1000)
	for i := 300; i < len(rms); i++ {
		if i%2 == 0 {
			rms[i] = 0.3
		} else {
			rms[i] = 0.002
		}
	}

	scenes, low := planScenes(rms, 360)
	if low {
		t.Fatal("lowActivity = true for a film with an active stretch")
	}
	if len(scenes) == 0 {
		t.Fatal("planScenes returned no scenes")
	}
	if got := scenes[0].StartMS; got < 290_000 || got > 320_000 {
		t.Errorf("best scene start = %d ms, want it inside the active stretch", got)
	}
	silentScore, _ := scoreWindow(rms, 0, 360)
	if scenes[0].Score <= silentScore {
		t.Errorf("active score %.4f <= silent score %.4f", scenes[0].Score, silentScore)
	}
	if len(scenes) > 3 {
		t.Errorf("scenes = %d, want at most 3", len(scenes))
	}
	for i := 1; i < len(scenes); i++ {
		if scenes[i].StartMS-scenes[i-1].StartMS < 360_000 {
			t.Errorf("scenes %d and %d overlap: %d and %d",
				i-1, i, scenes[i-1].StartMS, scenes[i].StartMS)
		}
	}
}

// TestActivityShortFilmUsesWholeFilm: a film shorter than the window is its
// own window, starting at 0.
func TestActivityShortFilmUsesWholeFilm(t *testing.T) {
	rms := make([]float64, 100)
	for i := range rms {
		rms[i] = 0.2
	}
	scenes, low := planScenes(rms, 360)
	if low {
		t.Fatal("lowActivity = true for an audible short film")
	}
	if len(scenes) != 1 || scenes[0].StartMS != 0 {
		t.Fatalf("scenes = %+v, want one scene at 0 ms", scenes)
	}
}

// TestActivityAllSilentPicksMidpoint: an all-silent film is a legal input; the
// midpoint is chosen and the manifest must say the activity was low.
func TestActivityAllSilentPicksMidpoint(t *testing.T) {
	rms := make([]float64, 1000)
	scenes, low := planScenes(rms, 360)
	if !low {
		t.Fatal("lowActivity = false for an all-silent film")
	}
	if len(scenes) != 1 {
		t.Fatalf("scenes = %d, want one", len(scenes))
	}
	if want := int64((1000 - 360) / 2 * 1000); scenes[0].StartMS != want {
		t.Errorf("midpoint start = %d, want %d", scenes[0].StartMS, want)
	}
}

// TestActivityWindowStaysInsideAShortFilm: when the film is only slightly
// longer than the window, 95%−W is negative for the start bound, and the
// lower bound must still be clamped so no window runs past the film end.
//
// The fixture is silent except for the film's last second, so the one legal
// window scores negative: a start one second past the last legal one is out of
// range and would otherwise win with a guarded score of 0.
func TestActivityWindowStaysInsideAShortFilm(t *testing.T) {
	for _, length := range []int{361, 370, 379} {
		rms := make([]float64, length)
		for i := range rms {
			rms[i] = 0.002
		}
		rms[length-1] = 0.3
		scenes, low := planScenes(rms, 360)
		if low || len(scenes) != 1 {
			t.Fatalf("len %d: scenes = %+v low = %v, want one audible scene", length, scenes, low)
		}
		if scenes[0].Score >= 0 {
			t.Errorf("len %d: legal window score = %.4f, want negative (so an out-of-range 0 would win)", length, scenes[0].Score)
		}
		start := int(scenes[0].StartMS / 1000)
		if want := length - 360; start != want {
			t.Errorf("len %d: start = %d s, want %d s (the last legal window)", length, start, want)
		}
		if start+360 > length {
			t.Errorf("len %d: window [%d,%d) runs past the film", length, start, start+360)
		}
	}
}

// TestReadRMSBucketsOneSecond: the decoder helper buckets samples into 1 s RMS
// values at the requested rate and tolerates a truncated final second.
func TestReadRMSBucketsOneSecond(t *testing.T) {
	pcm := pcmStream(2, 8000, func(int) float64 { return 0.5 })
	pcm = append(pcm, 0x01) // an odd trailing byte must not panic or misread

	rms, err := readRMS(bytes.NewReader(pcm), 8000)
	if err != nil {
		t.Fatalf("readRMS: %v", err)
	}
	if len(rms) != 2 {
		t.Fatalf("buckets = %d, want 2", len(rms))
	}
	for i, v := range rms {
		if v < 0.49 || v > 0.51 {
			t.Errorf("rms[%d] = %.3f, want ~0.5", i, v)
		}
	}
}
