package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// shapeKind is the kind of filled shape a test draws.
type shapeKind int

const (
	kindBox shapeKind = iota
	kindCircle
	kindTriangle
)

// drawShape paints a filled white shape of the given kind onto a black canvas and
// returns the image together with the number of pixels it painted.
func drawShape(t *testing.T, kind shapeKind, cx, cy, size int) (*image.RGBA, int) {
	t.Helper()
	const side = 600
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	count := 0
	switch kind {
	case kindBox:
		half := size / 2
		for y := cy - half; y < cy+half; y++ {
			for x := cx - half; x < cx+half; x++ {
				img.Set(x, y, white)
				count++
			}
		}
	case kindCircle:
		r := size / 2
		for y := cy - r; y < cy+r; y++ {
			for x := cx - r; x < cx+r; x++ {
				if (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r {
					img.Set(x, y, white)
					count++
				}
			}
		}
	case kindTriangle:
		// Upright isoceles triangle: apex on top, base at the bottom.
		r := size / 2
		top := cy - r
		bottom := cy + r
		for y := top; y <= bottom; y++ {
			// half width shrinks linearly from r at the base to 0 at the apex.
			half := float64(y-top) * float64(r) / float64(bottom-top)
			for x := int(math.Floor(float64(cx) - half)); x <= int(math.Ceil(float64(cx)+half)); x++ {
				img.Set(x, y, white)
				count++
			}
		}
	default:
		t.Fatalf("unknown shape kind %d", kind)
	}
	return img, count
}

// drawRotatedShape paints the same shape rotated by the given angle (degrees) around
// its own centre.
func drawRotatedShape(t *testing.T, kind shapeKind, cx, cy, size int, deg float64) (*image.RGBA, int) {
	t.Helper()
	const side = 600
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	rad := deg * math.Pi / 180
	sin, cos := math.Sin(rad), math.Cos(rad)

	// Point in the shape's own (unrotated) coordinate system.
	inside := func(px, py float64) bool {
		switch kind {
		case kindBox:
			half := float64(size) / 2
			return px >= -half && px < half && py >= -half && py < half
		case kindCircle:
			r := float64(size) / 2
			return px*px+py*py <= r*r
		case kindTriangle:
			r := float64(size) / 2
			if py < -r || py > r {
				return false
			}
			half := (py + r) * r / (2 * r)
			return math.Abs(px) <= half
		}
		t.Fatalf("unknown shape kind %d", kind)
		return false
	}

	count := 0
	reach := size
	for y := cy - reach; y <= cy+reach; y++ {
		for x := cx - reach; x <= cx+reach; x++ {
			dx, dy := float64(x-cx), float64(y-cy)
			// Rotate the sample point by -deg so the shape is drawn rotated.
			px := dx*cos + dy*sin
			py := -dx*sin + dy*cos
			if inside(px, py) {
				img.Set(x, y, white)
				count++
			}
		}
	}
	return img, count
}

// detectOn runs the detector over an image and returns the shapes it found.
func detectOn(t *testing.T, img image.Image) []Shape {
	t.Helper()
	lum, w, h := luminance(img)
	work := topHat(lum, w, h, topHatRadius)
	threshold, _ := otsuThreshold(work)
	return keepShapes(findBlobs(lum, work, w, h, threshold, DetectOptions{MinArea: 1}), DetectOptions{MinArea: 1, MaxShapes: 20, MinMatch: 0, MinContrast: 0})
}

func TestClassifyShapes(t *testing.T) {
	cases := []struct {
		name string
		kind shapeKind
		want ShapeType
	}{
		{name: "box", kind: kindBox, want: ShapeBox},
		{name: "circle", kind: kindCircle, want: ShapeCircle},
		{name: "triangle", kind: kindTriangle, want: ShapeTriangle},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img, area := drawShape(t, tc.kind, 300, 300, 30)
			shapes := detectOn(t, img)
			if len(shapes) != 1 {
				t.Fatalf("expected 1 shape, got %d: %+v", len(shapes), shapes)
			}
			got := shapes[0]
			if got.Type != tc.want {
				t.Errorf("shape type: got %q, want %q (shape=%+v)", got.Type, tc.want, got)
			}
			if got.Area != area {
				t.Errorf("shape area: got %d, want %d drawn white pixels", got.Area, area)
			}
			if got.Confidence <= 0 || got.Confidence > 1 {
				t.Errorf("confidence: got %v, want in (0,1]", got.Confidence)
			}
		})
	}
}

func TestClassifyRotated(t *testing.T) {
	const deg = 30.0
	cases := []struct {
		name string
		kind shapeKind
		want ShapeType
	}{
		{name: "box", kind: kindBox, want: ShapeBox},
		{name: "circle", kind: kindCircle, want: ShapeCircle},
		{name: "triangle", kind: kindTriangle, want: ShapeTriangle},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img, area := drawRotatedShape(t, tc.kind, 300, 300, 30, deg)
			shapes := detectOn(t, img)
			if len(shapes) != 1 {
				t.Fatalf("expected 1 shape, got %d: %+v", len(shapes), shapes)
			}
			got := shapes[0]
			if got.Type != tc.want {
				t.Errorf("rotated %.0f deg shape type: got %q, want %q (shape=%+v)", deg, got.Type, tc.want, got)
			}
			if got.Area != area {
				t.Errorf("rotated shape area: got %d, want %d drawn white pixels", got.Area, area)
			}
			if got.Confidence <= 0 || got.Confidence > 1 {
				t.Errorf("confidence: got %v, want in (0,1]", got.Confidence)
			}
		})
	}
}

// serveJPEG starts a server that always answers with the given image as JPEG.
func serveJPEG(t *testing.T, img image.Image) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	raw := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDetectEndToEnd(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 600, 400))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	// A box and a disc, far enough apart that their blobs never touch.
	for y := 100; y < 130; y++ {
		for x := 50; x < 80; x++ {
			img.Set(x, y, white)
		}
	}
	cx, cy, r := 400, 200, 15
	for y := cy - r; y < cy+r; y++ {
		for x := cx - r; x < cx+r; x++ {
			if (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r {
				img.Set(x, y, white)
			}
		}
	}

	srv := serveJPEG(t, img)

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 50})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if res == nil {
		t.Fatal("Detect returned nil result")
	}
	if len(res.Shapes) != 2 {
		t.Fatalf("expected 2 shapes, got %d: %+v", len(res.Shapes), res.Shapes)
	}
	got := map[ShapeType]int{}
	for _, s := range res.Shapes {
		got[s.Type]++
	}
	if got[ShapeBox] != 1 || got[ShapeCircle] != 1 {
		t.Errorf("shape types: got %+v, want one box and one circle", res.Shapes)
	}
	if res.Threshold < 0 || res.Threshold > 255 {
		t.Errorf("threshold: got %d, want in 0..255", res.Threshold)
	}
	if res.Contrast < 0 || res.Contrast > 1 {
		t.Errorf("contrast: got %v, want in 0..1", res.Contrast)
	}
	if res.Image == nil {
		t.Error("image is nil")
	}
}

func TestDetectNoShapes(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 300))
	srv := serveJPEG(t, img)

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 50})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 0 {
		t.Errorf("expected 0 shapes on a black frame, got %d: %+v", len(res.Shapes), res.Shapes)
	}
	if res.Contrast < 0 || res.Contrast > 1 {
		t.Errorf("contrast: got %v, want in 0..1", res.Contrast)
	}
	if res.Image == nil {
		t.Error("image is nil")
	}
}

func TestMinArea(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 300))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 100; y < 110; y++ {
		for x := 100; x < 110; x++ {
			img.Set(x, y, white)
		}
	}
	srv := serveJPEG(t, img)

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 200})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 0 {
		t.Errorf("expected the 10x10 speck to be ignored with MinArea 200, got %d: %+v", len(res.Shapes), res.Shapes)
	}
}

// TestDetectNightFixtureAllShapes runs the detector over a night frame that holds one
// of each shape: a square of tape at (405,280), a triangle at (357,337) and a disc at
// (453,337).
func TestDetectNightFixtureAllShapes(t *testing.T) {
	path := "../fixtures/bins_night_all_shapes.jpg"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("fixture %s is not available: %v", path, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 150})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}

	want := []struct {
		shape ShapeType
		x, y  int
	}{
		{ShapeBox, 405, 280},
		{ShapeTriangle, 357, 337},
		{ShapeCircle, 453, 337},
	}
	for _, w := range want {
		found := false
		for _, s := range res.Shapes {
			if s.Type != w.shape {
				continue
			}
			if s.X > w.x+25 || s.X < w.x-25 || s.Y > w.y+25 || s.Y < w.y-25 {
				continue
			}
			found = true
			break
		}
		if !found {
			t.Errorf("no %s found near (%d,%d): %+v", w.shape, w.x, w.y, res.Shapes)
		}
	}

	// All three have to come out as detected shapes, not just be reported.
	seen := map[string]bool{}
	for _, d := range res.Detected {
		seen[d] = true
	}
	for _, w := range []string{"box", "circle", "triangle"} {
		if !seen[w] {
			t.Errorf("%s was not detected: %v", w, res.Detected)
		}
	}

	// The lit band along the top of the frame is not a shape and must not be
	// reported as one.
	for _, s := range res.Shapes {
		if s.Y < 120 && s.W > 150 {
			t.Errorf("the bright band was reported as a shape: %+v", s)
		}
	}
}

// TestDetectDrawsShapes checks that the reported shapes are drawn on the image that
// comes back, so a caller can see what was found.
func TestDetectDrawsShapes(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 85; y < 115; y++ {
		for x := 85; x < 115; x++ {
			img.Set(x, y, white)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	data := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	res, err := Detect(context.Background(), "", data, nil, DetectOptions{MinArea: 100})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 1 {
		t.Fatalf("expected 1 shape, got %d: %+v", len(res.Shapes), res.Shapes)
	}

	out, ok := res.Image.(*image.NRGBA)
	if !ok {
		t.Fatalf("image is a %T, want an NRGBA", res.Image)
	}
	// The outline is coloured; the frame it was drawn on is not.
	coloured := 0
	bounds := out.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, _ := out.At(x, y).RGBA()
			if r != g || g != b {
				coloured++
			}
		}
	}
	if coloured == 0 {
		t.Error("no shape was drawn on the image")
	}

	// The outline is drawn just outside the shape, so the white patch inside it is
	// still white.
	shape := res.Shapes[0]
	edge := 0
	for x := shape.X; x < shape.X+shape.W; x++ {
		r, g, b, _ := out.At(x, shape.Y).RGBA()
		if r != g || g != b {
			edge++
		}
	}
	if edge != 0 {
		t.Errorf("the outline is drawn over the shape: %d coloured pixels on its top edge", edge)
	}

	// And the outline is there, three pixels thick, just outside it.
	edge = 0
	for x := shape.X; x < shape.X+shape.W; x++ {
		r, g, b, _ := out.At(x, shape.Y-1).RGBA()
		if r != g || g != b {
			edge++
		}
	}
	if edge < 3 {
		t.Errorf("no outline just outside the shape: %d coloured pixels", edge)
	}
}

// TestDetectedShapes checks that the simplified list only holds the shapes the service
// is sure about.
func TestDetectedShapes(t *testing.T) {
	shapes := []Shape{
		{Type: ShapeBox, Confidence: 0.9},
		{Type: ShapeCircle, Confidence: 0.51},
		{Type: ShapeTriangle, Confidence: 0.5},
		{Type: ShapeCircle, Confidence: 0.2},
	}

	got := detectedShapes(shapes)
	want := []string{"box", "circle"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
			break
		}
	}
}

// TestDetectDaylightFixture checks the daylight frames. The tape is washed out by the
// sun, so the safe answer is "no shapes" rather than a wrong one.
func TestDetectDaylightFixture(t *testing.T) {
	for _, name := range []string{"bins_day_autexposure.jpg", "bins_day_short_exposure.jpg"} {
		t.Run(name, func(t *testing.T) {
			path := "../fixtures/" + name
			data, err := os.ReadFile(path)
			if err != nil {
				t.Skipf("fixture %s is not available: %v", path, err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write(data)
			}))
			defer srv.Close()

			res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 150})
			if err != nil {
				t.Fatalf("Detect: %v", err)
			}
			if len(res.Shapes) != 0 {
				t.Errorf("a daylight frame reported %d shapes, want none: %+v", len(res.Shapes), res.Shapes)
			}
			if len(res.Detected) != 0 {
				t.Errorf("a daylight frame detected %v, want none", res.Detected)
			}
		})
	}
}

// TestDetectDaylightBorderedFixture checks a daylight frame where every marker has a
// black border: a small black edge is what separates the tape from the bin face once
// the tape is no brighter than the bin itself, so all three shapes must come through.
func TestDetectDaylightBorderedFixture(t *testing.T) {
	path := "../fixtures/bins_day_bordered.jpg"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("fixture %s is not available: %v", path, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}

	got := map[ShapeType]bool{}
	for _, s := range res.Shapes {
		got[s.Type] = true
	}
	for _, want := range []ShapeType{ShapeBox, ShapeCircle, ShapeTriangle} {
		if !got[want] {
			t.Errorf("a daylight frame with a bordered %s did not report it: %+v", want, res.Shapes)
		}
	}
}

// TestDecodeImageData reads an image from base64, with and without a data URL prefix.
func TestDecodeImageData(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 10; y < 30; y++ {
		for x := 10; x < 30; x++ {
			img.Set(x, y, white)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	raw := base64.StdEncoding.EncodeToString(buf.Bytes())

	for name, data := range map[string]string{
		"raw base64": raw,
		"data url":   "data:image/jpeg;base64," + raw,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := DecodeImageData(data)
			if err != nil {
				t.Fatalf("DecodeImageData: %v", err)
			}
			if got.Bounds().Dx() != 40 || got.Bounds().Dy() != 40 {
				t.Errorf("size: got %v, want 40x40", got.Bounds())
			}
		})
	}

	if _, err := DecodeImageData(""); err == nil {
		t.Error("expected an error for empty image data")
	}
	if _, err := DecodeImageData("not base64 at all!!"); err == nil {
		t.Error("expected an error for junk image data")
	}
}

// TestDetectInlineImage analyses a frame that was sent inline instead of pulled from
// a camera.
func TestDetectInlineImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 85; y < 115; y++ {
		for x := 85; x < 115; x++ {
			img.Set(x, y, white)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	data := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	res, err := Detect(context.Background(), "", data, nil, DetectOptions{MinArea: 100})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 1 {
		t.Fatalf("expected 1 shape, got %d: %+v", len(res.Shapes), res.Shapes)
	}
	if res.Shapes[0].Type != ShapeBox {
		t.Errorf("shape type: got %q, want %q", res.Shapes[0].Type, ShapeBox)
	}
}

// TestDetectNightFixture runs the detector over a real night frame from the camera.
// The frame holds one square of reflective tape, roughly 30x30 pixels, at (402, 282).
func TestDetectNightFixture(t *testing.T) {
	path := "../fixtures/bins_night_square_only.jpg"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("fixture %s is not available: %v", path, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	res, err := Detect(context.Background(), srv.URL, "", nil, DetectOptions{MinArea: 200})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}

	// The tape is the only small, square, saturated blob in the frame.
	for _, s := range res.Shapes {
		if s.Type != ShapeBox {
			continue
		}
		if s.X < 390 || s.X > 415 || s.Y < 270 || s.Y > 295 {
			continue
		}
		if s.W < 20 || s.W > 45 || s.H < 20 || s.H > 45 {
			continue
		}
		return
	}
	t.Errorf("no square of tape found near (402,282): %+v", res.Shapes)
}

// TestCropImage checks that a crop returns a 0-based copy restricted to the rectangle,
// clamped to the image, and that no crop (or an empty one) leaves the image whole.
func TestCropImage(t *testing.T) {
	img, _ := drawShape(t, kindBox, 100, 100, 20) // white box inside (90,90)-(109,109)

	cropped := cropImage(img, &CropRect{X0: 50, Y0: 50, X1: 150, Y1: 150})
	if w, h := cropped.Bounds().Dx(), cropped.Bounds().Dy(); w != 100 || h != 100 {
		t.Fatalf("crop is %dx%d, want 100x100", w, h)
	}
	if cropped.Bounds().Min.X != 0 || cropped.Bounds().Min.Y != 0 {
		t.Fatalf("crop not re-based to (0,0): %v", cropped.Bounds())
	}
	// The white box at (90,90) in the full frame is at (40,40) inside the crop.
	r, g, b, _ := cropped.At(40, 40).RGBA()
	if r>>8 < 200 || g>>8 < 200 || b>>8 < 200 {
		t.Fatalf("pixel (40,40) in crop = (%d,%d,%d), want white", r>>8, g>>8, b>>8)
	}

	// Clamped to the image.
	clamped := cropImage(img, &CropRect{X0: -10, Y0: -10, X1: 10000, Y1: 10000})
	if w, h := clamped.Bounds().Dx(), clamped.Bounds().Dy(); w != 600 || h != 600 {
		t.Fatalf("clamped crop is %dx%d, want whole 600x600", w, h)
	}

	// A crop that misses the image leaves it whole.
	if got := cropImage(img, &CropRect{X0: 1000, Y0: 1000, X1: 2000, Y1: 2000}); got.Bounds().Dx() != 600 {
		t.Fatalf("off-image crop changed the frame: %v", got.Bounds())
	}
	// No crop leaves it untouched.
	if got := cropImage(img, nil); got != img {
		t.Fatalf("nil crop returned a different image")
	}
}

// TestDetectCropOutput checks that crop restricts everything to that rectangle and the
// returned image is the cropped frame, not the whole snapshot.
func TestDetectCropOutput(t *testing.T) {
	img, _ := drawShape(t, kindBox, 150, 150, 30) // box inside the crop
	for y := 450 - 15; y < 450+15; y++ {          // a second marker, outside
		for x := 450 - 15; x < 450+15; x++ {
			img.Set(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	res, err := Detect(context.Background(), "", dataURL, nil, DetectOptions{
		Crop: &CropRect{X0: 50, Y0: 50, X1: 300, Y1: 300},
	})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(res.Shapes) != 1 || res.Shapes[0].Type != ShapeBox {
		t.Fatalf("crop reported %+v, want just the box inside the crop", res.Shapes)
	}
	if w, h := res.Image.Bounds().Dx(), res.Image.Bounds().Dy(); w != 250 || h != 250 {
		t.Fatalf("returned image is %dx%d, want 250x250 (the crop)", w, h)
	}
	if s := res.Shapes[0]; s.CenterX < 95 || s.CenterX > 105 || s.CenterY < 95 || s.CenterY > 105 {
		t.Fatalf("center (%.1f,%.1f), want ~(100,100) relative to the crop", s.CenterX, s.CenterY)
	}
}
