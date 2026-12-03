package service

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeCamera is a stand-in camera that exposes an exposure value.
type fakeCamera struct {
	mu       sync.Mutex
	value    int
	posted   []map[string]any
	authSeen []string
}

func (c *fakeCamera) set(v int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value = v
}

func (c *fakeCamera) lastPost() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.posted) == 0 {
		return nil
	}
	return c.posted[len(c.posted)-1]
}

func (c *fakeCamera) authHeader() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.authSeen) == 0 {
		return ""
	}
	return c.authSeen[len(c.authSeen)-1]
}

// startFakeCamera serves a camera that answers GET /exposure with the current value
// and accepts POST /exposure. When nested is true the value sits under
// "attributes" so the dotted value key can be exercised.
func startFakeCamera(t *testing.T, nested bool) (*fakeCamera, *httptest.Server) {
	t.Helper()
	cam := &fakeCamera{value: 40}

	mux := http.NewServeMux()
	mux.HandleFunc("/exposure", func(w http.ResponseWriter, r *http.Request) {
		cam.mu.Lock()
		cam.authSeen = append(cam.authSeen, r.Header.Get("Authorization"))
		value := cam.value
		cam.mu.Unlock()

		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			body := map[string]any{}
			_ = json.Unmarshal(raw, &body)
			cam.mu.Lock()
			cam.posted = append(cam.posted, body)
			cam.mu.Unlock()
			if v, ok := numberOf(body["exposure"]); ok {
				cam.set(v)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if nested {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"attributes": map[string]any{"exposure": value},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"exposure": value})
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return cam, srv
}

// numberOf reads a JSON value that may be a number or a numeric string.
func numberOf(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case string:
		i, err := strconv.Atoi(n)
		if err != nil {
			return 0, false
		}
		return i, true
	}
	return 0, false
}

// contrastScore scores a frame the way the hunt does when the caller expects nothing
// in particular: how cleanly it splits in two.
func contrastScore(img image.Image) float64 {
	lum, _, _ := luminance(img)
	_, eta := otsuThreshold(lum)
	return eta
}

func newController(spec ExposureSpec) *exposureController {
	return &exposureController{spec: spec, client: &http.Client{Timeout: 5 * time.Second}}
}

// testChannel is the one channel the fake camera exposes.
func testChannel(srvURL string) ExposureChannel {
	return ExposureChannel{
		Name: "exposure",
		Get:  ExposureCall{URL: srvURL + "/exposure"},
		Set: ExposureCall{URL: srvURL + "/exposure", Method: http.MethodPost,
			Body: map[string]any{"exposure": "{{value}}"}},
		ValueKey: "exposure",
	}
}

func TestExposureCurrent(t *testing.T) {
	_, srv := startFakeCamera(t, false)
	ch := testChannel(srv.URL)
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	got, err := e.current(context.Background(), ch)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if got != 40 {
		t.Errorf("current: got %d, want 40", got)
	}
}

func TestExposureSet(t *testing.T) {
	cam, srv := startFakeCamera(t, false)
	ch := testChannel(srv.URL)
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	if err := e.setTo(context.Background(), ch, 77); err != nil {
		t.Fatalf("set: %v", err)
	}
	body := cam.lastPost()
	if body == nil {
		t.Fatal("server never received a POST")
	}
	raw, ok := body["exposure"]
	if !ok {
		t.Fatalf("posted body: got %v, want an \"exposure\" key", body)
	}
	v, ok := numberOf(raw)
	if !ok {
		t.Fatalf("posted exposure: got %v (%T), want 77", raw, raw)
	}
	if v != 77 {
		t.Errorf("posted exposure: got %v, want 77 (raw body %v)", v, body)
	}
}

func TestExposureTemplate(t *testing.T) {
	cam, srv := startFakeCamera(t, false)
	ch := testChannel(srv.URL)
	ch.Set = ExposureCall{URL: srv.URL + "/exposure", Method: http.MethodPost,
		Body: map[string]any{"value": "{{value}}"}}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	if err := e.setTo(context.Background(), ch, 55); err != nil {
		t.Fatalf("set: %v", err)
	}
	body := cam.lastPost()
	if body == nil {
		t.Fatal("server never received a POST")
	}
	got, ok := body["value"]
	if !ok {
		t.Fatalf("posted body: got %v, want a \"value\" key", body)
	}
	switch v := got.(type) {
	case string:
		if v != "55" {
			t.Errorf("posted value: got %q, want \"55\"", v)
		}
	case float64:
		if int(v) != 55 {
			t.Errorf("posted value: got %v, want 55", v)
		}
	default:
		t.Errorf("posted value: got %T(%v), want 55", got, got)
	}
}

func TestExposureToken(t *testing.T) {
	cam, srv := startFakeCamera(t, false)
	ch := testChannel(srv.URL)
	ch.Get.Headers = map[string]string{"Authorization": "Bearer secret"}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	if _, err := e.current(context.Background(), ch); err != nil {
		t.Fatalf("current: %v", err)
	}
	if got := cam.authHeader(); got != "Bearer secret" {
		t.Errorf("Authorization header: got %q, want %q", got, "Bearer secret")
	}
}

// TestExposureDottedValueKey reads a value from a nested object.
func TestExposureDottedValueKey(t *testing.T) {
	_, srv := startFakeCamera(t, true)
	ch := testChannel(srv.URL)
	ch.ValueKey = "attributes.exposure"
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	got, err := e.current(context.Background(), ch)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if got != 40 {
		t.Errorf("current: got %d, want 40", got)
	}
}

// TestExposureStateAsText reads a value that a service reports as text, which is how
// Home Assistant hands back an entity state.
func TestExposureStateAsText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entity_id":"number.aec","state":"600"}`))
	}))
	defer srv.Close()

	ch := ExposureChannel{Name: "aec", Get: ExposureCall{URL: srv.URL}, ValueKey: "state"}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	got, err := e.current(context.Background(), ch)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if got != 600 {
		t.Errorf("current: got %d, want 600", got)
	}
}

// TestExposureQuery checks that a query parameter carries the value, which is how the
// ESPHome entity API takes it.
func TestExposureQuery(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	ch := ExposureChannel{Name: "aec", Set: ExposureCall{URL: srv.URL + "/number/aec/set", Method: http.MethodPost,
		Query: map[string]string{"value": "{{value}}"}}}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})
	if err := e.setTo(context.Background(), ch, 320); err != nil {
		t.Fatalf("set: %v", err)
	}
	if seen != "value=320" {
		t.Errorf("query: got %q, want %q", seen, "value=320")
	}
}

// TestExposureListReply checks that a reply which is a list rather than an object is
// accepted, which is how Home Assistant answers a service call.
func TestExposureListReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"entity_id":"number.aec","state":"600"}]`))
	}))
	defer srv.Close()

	ch := ExposureChannel{Name: "aec", Set: ExposureCall{URL: srv.URL, Method: http.MethodPost}}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})
	if err := e.setTo(context.Background(), ch, 600); err != nil {
		t.Fatalf("set: %v", err)
	}
}

// TestExposureRetries checks that a dropped connection is retried rather than
// failing the request: the camera resets connections when it is busy.
func TestExposureRetries(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			// Hang up without an answer.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("server cannot hijack the connection")
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Fatalf("hijack: %v", err)
			}
			conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exposure": 40}`))
	}))
	defer srv.Close()

	ch := ExposureChannel{Name: "exposure", Get: ExposureCall{URL: srv.URL}, ValueKey: "exposure"}
	e := newController(ExposureSpec{Channels: []ExposureChannel{ch}})

	got, err := e.current(context.Background(), ch)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if got != 40 {
		t.Errorf("current: got %d, want 40", got)
	}
	if calls < 2 {
		t.Errorf("calls: got %d, want the first attempt to be retried", calls)
	}
}

// TestExposurePrepare checks that the prepare calls run before the hunt.
func TestExposurePrepare(t *testing.T) {
	var prepared int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prepared++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exposure": 40}`))
	}))
	defer srv.Close()

	spec := &ExposureSpec{
		Channels: []ExposureChannel{{Name: "exposure", Get: ExposureCall{URL: srv.URL}, ValueKey: "exposure"}},
		Prepare:  []ExposureCall{{URL: srv.URL, Method: http.MethodPost}},
	}
	if _, _, err := captureFrame(context.Background(), startFakeImageCamera(t).URL+"/image", spec, contrastScore); err != nil {
		t.Fatalf("captureFrame: %v", err)
	}
	if prepared == 0 {
		t.Error("prepare call was never made")
	}
}

// startFakeImageCamera serves a camera frame as JPEG at /image.
func startFakeImageCamera(t *testing.T) *httptest.Server {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 50; y < 150; y++ {
		for x := 50; x < 150; x++ {
			img.Set(x, y, white)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	raw := buf.Bytes()

	mux := http.NewServeMux()
	mux.HandleFunc("/image", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(raw)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestCaptureFrame(t *testing.T) {
	_, srv := startFakeCamera(t, false)
	imgSrv := startFakeImageCamera(t)

	spec := &ExposureSpec{
		Channels: []ExposureChannel{testChannel(srv.URL)},
		Tries:    1,
		SettleMS: 1,
	}

	frame, info, err := captureFrame(context.Background(), imgSrv.URL+"/image", spec, contrastScore)
	if err != nil {
		t.Fatalf("captureFrame: %v", err)
	}
	if frame == nil {
		t.Fatal("captureFrame returned a nil frame")
	}
	if info == nil {
		t.Fatal("captureFrame returned nil ExposureInfo")
	}
	if info.Initial["exposure"] != 40 {
		t.Errorf("ExposureInfo.Initial: got %d, want 40", info.Initial["exposure"])
	}
	if info.Final["exposure"] != 40 {
		t.Errorf("ExposureInfo.Final: got %d, want 40", info.Final["exposure"])
	}
}

// TestClampRange checks that a channel is held inside its range, including a negative
// minimum (the camera's contrast runs from -2 to 2), and that no bounds means no clamp.
func TestClampRange(t *testing.T) {
	e := &exposureController{}
	contrast := ExposureChannel{Min: -2, Max: 2, Step: 1}
	for _, tc := range []struct {
		name  string
		ch    ExposureChannel
		value int
		want  int
	}{
		{"contrast below min", contrast, -3, -2},
		{"contrast above max", contrast, 3, 2},
		{"contrast in range", contrast, 1, 1},
		{"no bounds", ExposureChannel{}, 1000, 1000},
		{"aec in range", ExposureChannel{Min: 60, Max: 1200, Step: 200}, 408, 408},
		{"aec below min", ExposureChannel{Min: 60, Max: 1200, Step: 200}, 0, 60},
	} {
		if got := e.clamp(tc.ch, tc.value); got != tc.want {
			t.Errorf("%s: clamp(%+v, %d) = %d, want %d", tc.name, tc.ch, tc.value, got, tc.want)
		}
	}
}
