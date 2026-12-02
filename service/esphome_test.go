package service

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// espHomeCamera is a fake ESPHome camera: it answers the entity calls the way the
// real one does, and its snapshot only shows the tape at the right exposure.
type espHomeCamera struct {
	mu       sync.Mutex
	aec      int
	contrast int
	irOn     bool
	seen     []string
}

// snapshot draws the camera's view: the tape only shows at a short exposure.
func (c *espHomeCamera) snapshot() image.Image {
	c.mu.Lock()
	aec := c.aec
	c.mu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	if aec > 100 {
		return img
	}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 80; y < 110; y++ {
		for x := 80; x < 110; x++ {
			img.Set(x, y, white)
		}
	}
	return img
}

func (c *espHomeCamera) handler(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.seen = append(c.seen, r.Method+" "+r.URL.Path)
	c.mu.Unlock()

	switch {
	case r.URL.Path == "/number/aec":
		c.mu.Lock()
		v := c.aec
		c.mu.Unlock()
		fmt.Fprintf(w, `{"name_id":"number/AEC","value":"%d","state":"%d"}`, v, v)
	case r.URL.Path == "/number/contrast":
		c.mu.Lock()
		v := c.contrast
		c.mu.Unlock()
		fmt.Fprintf(w, `{"name_id":"number/Contrast","value":"%d","state":"%d"}`, v, v)
	case r.URL.Path == "/light/ir_led":
		c.mu.Lock()
		on, brightness := c.irOn, 255
		c.mu.Unlock()
		state := "OFF"
		if on {
			state = "ON"
		}
		fmt.Fprintf(w, `{"name_id":"light/IR LED","value":"%s","state":"%s","brightness":%d}`, state, state, brightness)
	case r.URL.Path == "/select/aec_mode":
		fmt.Fprint(w, `{"name_id":"select/AEC Mode","value":"Manual","state":"Manual"}`)
	case strings.HasSuffix(r.URL.Path, "/set"):
		if v := r.URL.Query().Get("value"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				break
			}
			c.mu.Lock()
			switch {
			case strings.Contains(r.URL.Path, "number/aec"):
				c.aec = n
			case strings.Contains(r.URL.Path, "number/contrast"):
				c.contrast = n
			}
			c.mu.Unlock()
		}
		// A successful POST answers with nothing.
		w.WriteHeader(http.StatusOK)
	case strings.Contains(r.URL.Path, "ir_led"):
		c.mu.Lock()
		c.irOn = strings.Contains(r.URL.Path, "turn_on")
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	default:
		// The snapshot.
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, c.snapshot(), nil)
	}
}

// TestEspHomeSpec checks that the service works out how to drive an ESPHome camera:
// the exposure time, the IR light and the contrast, and puts the camera back.
func TestEspHomeSpec(t *testing.T) {
	cam := &espHomeCamera{aec: 208}
	srv := httptest.NewServer(http.HandlerFunc(cam.handler))
	defer srv.Close()

	spec := espHomeSpec(context.Background(), srv.URL+"/")
	if spec == nil {
		t.Fatal("no spec built for an ESPHome camera")
	}

	names := make([]string, 0, len(spec.Channels))
	for _, ch := range spec.Channels {
		names = append(names, ch.Name)
	}
	want := []string{"aec", "ir", "contrast"}
	if len(names) != len(want) {
		t.Fatalf("channels: got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("channel %d: got %q, want %q", i, names[i], want[i])
		}
	}

	// The camera is switched out of automatic exposure for the hunt and put back.
	if len(spec.Prepare) == 0 || !strings.Contains(spec.Prepare[0].URL, "aec_mode/set") {
		t.Errorf("prepare: got %+v, want the aec mode switched to manual", spec.Prepare)
	}
	restored := false
	for _, r := range spec.Restore {
		if strings.Contains(r.URL, "aec_mode/set") {
			restored = true
			if r.Query["option"] != "Auto" {
				t.Errorf("restore: got option %q, want Auto", r.Query["option"])
			}
		}
	}
	if !restored {
		t.Errorf("restore: got %+v, want the aec mode put back", spec.Restore)
	}
}

// TestEspHomeSpecNotACamera checks that a camera that is not an ESPHome device is
// left alone: the service takes a single frame of it.
func TestEspHomeSpecNotACamera(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"not":"an entity"}`)
	}))
	defer srv.Close()

	if spec := espHomeSpec(context.Background(), srv.URL+"/"); spec != nil {
		t.Fatalf("got a spec for a camera that is not ESPHome: %+v", spec)
	}
}

// TestDetectESPHomeCameraHunt drives the detector against a fake ESPHome camera. The
// tape only shows in the frame at a short exposure, so the service has to work out
// the exposure itself to find it.
func TestDetectESPHomeCameraHunt(t *testing.T) {
	cam := &espHomeCamera{aec: 208}
	srv := httptest.NewServer(http.HandlerFunc(cam.handler))
	defer srv.Close()

	res, err := Detect(context.Background(), srv.URL+"/", "", nil, DetectOptions{MinArea: 150})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 1 {
		t.Fatalf("expected 1 shape, got %d: %+v", len(res.Shapes), res.Shapes)
	}
	if res.Shapes[0].Type != ShapeBox {
		t.Errorf("shape type: got %q, want %q", res.Shapes[0].Type, ShapeBox)
	}
	if res.Exposure == nil {
		t.Fatal("no exposure info")
	}
	if !res.Exposure.Adjusted {
		t.Errorf("the camera was not moved: %+v", res.Exposure)
	}
	if res.Exposure.Final["aec"] >= 100 {
		t.Errorf("the hunt did not find the short exposure: %+v", res.Exposure)
	}
}

// TestDetectESPHomeCameraLeavesCameraAlone checks that the camera is put back the
// way it was found after the hunt.
func TestDetectESPHomeCameraLeavesCameraAlone(t *testing.T) {
	cam := &espHomeCamera{aec: 208}
	srv := httptest.NewServer(http.HandlerFunc(cam.handler))
	defer srv.Close()

	if _, err := Detect(context.Background(), srv.URL+"/", "", nil, DetectOptions{MinArea: 150}); err != nil {
		t.Fatalf("Detect: %v", err)
	}

	cam.mu.Lock()
	defer cam.mu.Unlock()
	if cam.aec != 208 {
		t.Errorf("the exposure time was left at %d, want 208", cam.aec)
	}
	if cam.irOn {
		t.Error("the IR light was left on")
	}
}

// TestEspHomeEntityNumber checks the numbers the camera reports, some of them as
// text.
func TestEspHomeEntityNumber(t *testing.T) {
	entity := map[string]any{"value": "208", "brightness": float64(255)}
	if v, ok := espHomeNumber(entity, "value"); !ok || v != 208 {
		t.Errorf("value: got %d, %v, want 208, true", v, ok)
	}
	if v, ok := espHomeNumber(entity, "brightness"); !ok || v != 255 {
		t.Errorf("brightness: got %d, %v, want 255, true", v, ok)
	}
	if _, ok := espHomeNumber(entity, "missing"); ok {
		t.Error("a missing value was found")
	}
}

// TestEspHomeBases checks where the service looks for the camera's web server.
func TestEspHomeBases(t *testing.T) {
	got := espHomeBases("http://camera:8081/")
	want := []string{"http://camera/", "http://camera:8081/"}
	if len(got) != len(want) {
		t.Fatalf("bases: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("base %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

// TestEspHomeEntityJSON keeps the fake camera's replies honest.
func TestEspHomeEntityJSON(t *testing.T) {
	var out map[string]any
	if err := json.Unmarshal([]byte(`{"value":"208"}`), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if v, ok := espHomeNumber(out, "value"); !ok || v != 208 {
		t.Errorf("value: got %d, %v, want 208, true", v, ok)
	}
}
