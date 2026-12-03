package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/disintegration/imaging"
	"github.com/rs/zerolog/log"
)

// ShapeType identifies the shape of a piece of reflective tape.
type ShapeType string

const (
	ShapeBox      ShapeType = "box"
	ShapeCircle   ShapeType = "circle"
	ShapeTriangle ShapeType = "triangle"
)

// Shape is one piece of reflective tape found in a frame.
type Shape struct {
	Type       ShapeType `json:"type"`
	Confidence float64   `json:"confidence"`
	Match      float64   `json:"match"`
	Saturation float64   `json:"saturation"`
	Contrast   float64   `json:"contrast"`
	X          int       `json:"x"`
	Y          int       `json:"y"`
	W          int       `json:"w"`
	H          int       `json:"h"`
	Area       int       `json:"area"`
	CenterX    float64   `json:"center_x"`
	CenterY    float64   `json:"center_y"`
}

// sureConfidence is the confidence a shape has to reach to be called detected.
const sureConfidence = 0.5

// CropRect restricts analysis to a rectangle of the frame, in pixels. X0/Y0 is the
// top-left corner, X1/Y1 the bottom-right (exclusive). Nil means the whole frame;
// the rectangle is clamped to the image.
type CropRect struct {
	X0 int `json:"x0"`
	Y0 int `json:"y0"`
	X1 int `json:"x1"`
	Y1 int `json:"y1"`
}

// DetectOptions tunes shape detection.
type DetectOptions struct {
	MinArea       int         `json:"min_area"`       // smallest blob to report, in pixels
	Level         float64     `json:"level"`          // fixed brightness threshold 0..1; 0 picks one automatically
	MaxShapes     int         `json:"max_shapes"`     // most shapes to report
	MinMatch      float64     `json:"min_match"`      // how well a blob has to fit its shape
	MinSaturation float64     `json:"min_saturation"` // how much of a blob has to be near the brightest pixel
	MinContrast   float64     `json:"min_contrast"`   // how much brighter a blob has to be than the ring around it
	Crop          *CropRect   `json:"crop"`           // restrict analysis to this rectangle; nil = whole frame
	ContrastBoost float64     `json:"contrast_boost"` // percentage contrast added to the cropped frame before the search; 0 = off
	Sharpen       float64     `json:"sharpen"`        // sharpening sigma applied to the cropped frame before the search; 0 = off
	Expect        []ShapeType `json:"expect"`         // shapes the caller expects, used to score frames
}

// DetectResult is the outcome of one detection pass.
type DetectResult struct {
	Shapes    []Shape
	Detected  []string
	Image     image.Image
	Threshold int
	Contrast  float64
	Exposure  *ExposureInfo
}

// detectedShapes are the shapes that came out with confidence, as their names.
func detectedShapes(shapes []Shape) []string {
	out := make([]string, 0, len(shapes))
	for _, s := range shapes {
		if s.Confidence <= sureConfidence {
			continue
		}
		out = append(out, string(s.Type))
	}
	return out
}

const (
	// Smallest blob worth reporting. A tape triangle seen at a distance is about
	// 110 pixels: a square of the same side is twice that, so cutting at 150 used
	// to lose the triangle while keeping the box.
	defaultMinArea   = 110
	defaultMaxShapes = 20
	defaultMinMatch  = 0.5
	// How much of a blob has to be as bright as the blob's own brightest pixel to
	// be reported. Off by default: the tape is lit unevenly — it has a hot core
	// and a soft edge — and a light in the room can be brighter than the tape, so
	// this filter used to throw away real tape. The match and contrast filters do
	// the work of telling tape from junk.
	defaultMinSaturation = 0
	// A blob has to be this much brighter than the ring around it to be tape. At
	// night the tape is a reflector on a dark room, so it scores far above this.
	// In daylight the tape is no brighter than the sunlit bin face, and it is the
	// black border around it that separates the two, so the bar is lower there.
	defaultMinContrast = 1.45
	// The radius of the window the top hat is taken over. It has to be wider than
	// the largest marker, so the tape survives and the room around it does not.
	topHatRadius = 20
	sweepStepDeg = 5
	// How wide the outline drawn around a detected shape is, in pixels.
	outlineThickness = 3
	// Contrast the exposure hunt aims for before it stops looking. A well separated
	// frame scores around 0.9, so this only stops the hunt when it is clearly done.
	qualityTarget = 0.9
	maxImageBytes = 10 << 20
)

// Detect finds every piece of reflective tape in a camera frame. When the camera is
// an ESPHome device the service works out for itself how to drive it and hunts for
// the frame where the tape comes out best. When imageData is set that frame is used
// as is instead of pulling one from the camera, and there is no exposure to hunt for.
func Detect(ctx context.Context, url string, imageData string, spec *ExposureSpec, opts DetectOptions) (*DetectResult, error) {
	if opts.MinArea <= 0 {
		opts.MinArea = defaultMinArea
	}
	if opts.MaxShapes <= 0 {
		opts.MaxShapes = defaultMaxShapes
	}
	if opts.MinMatch <= 0 {
		opts.MinMatch = defaultMinMatch
	}
	// A negative saturation means the caller did not set one: the default is used.
	// Zero is a real setting — it turns the filter off.
	if opts.MinSaturation < 0 {
		opts.MinSaturation = defaultMinSaturation
	}
	if opts.MinContrast <= 0 {
		opts.MinContrast = defaultMinContrast
	}

	var frame image.Image
	var exposure *ExposureInfo
	var err error
	if imageData != "" {
		frame, err = DecodeImageData(imageData)
		if err != nil {
			return nil, err
		}
		exposure = &ExposureInfo{}
	} else {
		if spec == nil {
			// The camera may be an ESPHome device: work out how to drive it.
			spec = espHomeSpec(ctx, url)
		}
		frame, exposure, err = captureFrame(ctx, url, spec, opts.score)
		if err != nil {
			return nil, err
		}
	}

	// The caller can restrict analysis to a rectangle of interest; everything
	// outside it — other bright objects, clutter — is ignored. A crop is output too.
	frame = cropImage(frame, opts.Crop)
	// Boost contrast and sharpen the cropped frame before searching for shapes, to
	// lift a weak marker (a small triangle) clear of its background. Off unless
	// asked for: pushing contrast too far merges a marker with what surrounds it.
	if opts.ContrastBoost > 0 {
		frame = imaging.AdjustContrast(frame, opts.ContrastBoost)
	}
	if opts.Sharpen > 0 {
		frame = imaging.Sharpen(frame, opts.Sharpen)
	}

	lum, w, h := luminance(frame)
	// Only what is brighter than its surroundings is of interest: the tape.
	work := topHat(lum, w, h, topHatRadius)
	// The frame is read at a few thresholds, and the one that shows the most tape
	// wins.
	found := detectFrame(lum, work, w, h, opts)
	shapes := found.shapes
	detected := detectedShapes(shapes)
	log.Info().
		Int("threshold", found.threshold).
		Float64("contrast", found.contrast).
		Int("shapes", len(shapes)).
		Strs("detected", detected).
		Msg("Shapes detected")

	return &DetectResult{
		Shapes:    shapes,
		Detected:  detected,
		Image:     drawShapes(frame, shapes),
		Threshold: found.threshold,
		Contrast:  found.contrast,
		Exposure:  exposure,
	}, nil
}

// cropImage returns a 0-based copy of img restricted to crop, or img itself when
// there is no crop. A rectangle that does not intersect the image leaves it whole.
func cropImage(img image.Image, crop *CropRect) image.Image {
	if crop == nil {
		return img
	}
	b := img.Bounds()
	r := image.Rectangle{
		Min: image.Pt(b.Min.X+crop.X0, b.Min.Y+crop.Y0),
		Max: image.Pt(b.Min.X+crop.X1, b.Min.Y+crop.Y1),
	}.Intersect(b)
	if r.Empty() {
		return img
	}
	return imaging.Crop(img, r)
}

// luminance flattens an image into an 8 bit luminance plane.
func luminance(img image.Image) ([]uint8, int, int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	lum := make([]uint8, 0, w*h)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			// 0.299R + 0.587G + 0.114B on 16 bit samples
			lum = append(lum, uint8((19595*r+38470*g+7471*bl)>>16>>8))
		}
	}
	return lum, w, h
}

// score rates a frame for the exposure hunt: higher is a better frame.
//
// The score is how well the tape comes out of the frame: the confidence of the
// shapes the caller expects, plus how much the brightest of them stands out from
// its surroundings. The second part matters when nothing comes out as a shape yet —
// that is the frame where the tape is starting to show, and it is what the hunt
// follows.
//
// Only things that look like a shape count: the lit band along the ceiling is
// bright, but it is not tape.
//
// The score is deliberately not how bright the frame is: a brighter frame separates
// well but lifts the background with it, and the tape ends up no clearer than before.
func (o DetectOptions) score(img image.Image) float64 {
	lum, w, h := luminance(cropImage(img, o.Crop))
	work := topHat(lum, w, h, topHatRadius)
	return detectFrame(lum, work, w, h, o).score
}

// detection is one reading of a frame: the threshold it was read at and the shapes
// that came out of it.
type detection struct {
	threshold int
	contrast  float64
	shapes    []Shape
	score     float64
}

// detectFrame reads a frame at every threshold the service is willing to use and
// keeps the reading that shows the most tape.
//
// The automatic threshold is Otsu's, and it splits the frame into the bright
// things and the rest. A marker that is lit only weakly — one that catches the IR
// light at a shallow angle — falls on the wrong side of that split and is lost, so
// the frame is read at a few lower thresholds as well. The junk that comes with
// them is thrown out by the match and contrast filters.
func detectFrame(lum []uint8, work []uint8, w, h int, opts DetectOptions) detection {
	levels := candidateLevels(opts)
	best := detection{score: -1}
	for _, level := range levels {
		threshold := 0
		if level > 0 {
			threshold = int(level * 255)
		} else {
			threshold, _ = otsuThreshold(work)
		}
		found := detectAt(lum, work, w, h, threshold, opts)
		found.contrast = separability(work, threshold)
		if found.score > best.score {
			best = found
		}
	}
	return best
}

// candidateLevels are the thresholds the frame is read at, as a fraction of the
// full scale. Zero means the automatic one.
func candidateLevels(opts DetectOptions) []float64 {
	if opts.Level > 0 {
		// The caller picked the threshold; it is the only one tried.
		return []float64{opts.Level}
	}
	return []float64{0, 0.06, 0.1, 0.15, 0.22}
}

// detectAt reads the frame at one threshold.
func detectAt(lum []uint8, work []uint8, w, h, threshold int, opts DetectOptions) detection {
	blobs := findBlobs(lum, work, w, h, threshold, opts)
	shapes := keepShapes(blobs, opts)

	// The score is what the caller would get back: the confidence of the shapes
	// that survived the filters. A frame whose tape is only starting to show still
	// scores through the standout term below, so the hunt keeps climbing from it.
	best := map[ShapeType]float64{}
	for _, s := range shapes {
		if s.Confidence > best[s.Type] {
			best[s.Type] = s.Confidence
		}
	}
	standout := 0.0
	for _, c := range blobs {
		if c.Shape.Match < opts.MinMatch {
			continue
		}
		if c.Shape.Contrast > standout {
			standout = c.Shape.Contrast
		}
	}
	confidence := 0.0
	for _, t := range opts.Expect {
		confidence += best[t]
	}

	return detection{
		threshold: threshold,
		shapes:    shapes,
		// The contrast is a ratio and the confidence is a number from 0 to 1, so
		// the contrast is brought onto the same scale before they are added.
		score: confidence + standout/10,
	}
}

// otsuThreshold returns the threshold that best splits a luminance plane into two
// classes, plus how well separated those classes are (0..1).
func otsuThreshold(lum []uint8) (int, float64) {
	var hist [256]int
	for _, v := range lum {
		hist[v]++
	}
	total := len(lum)
	if total == 0 {
		return 0, 0
	}

	sum := 0.0
	for i, c := range hist {
		sum += float64(i) * float64(c)
	}

	sumB, wB := 0.0, 0
	// A frame with no split at all (uniform) keeps maxVar at 0 and scores 0 contrast.
	maxVar, threshold := 0.0, 0
	for t := 0; t < 256; t++ {
		wB += hist[t]
		if wB == 0 {
			continue
		}
		wF := total - wB
		if wF == 0 {
			break
		}
		sumB += float64(t) * float64(hist[t])
		mB := sumB / float64(wB)
		mF := (sum - sumB) / float64(wF)
		// Between class variance with the class weights as fractions, so the ratio
		// against the total variance lands in 0..1.
		v := (float64(wB) / float64(total)) * (float64(wF) / float64(total)) * (mB - mF) * (mB - mF)
		if v > maxVar {
			maxVar, threshold = v, t
		}
	}
	return threshold, maxVar / totalVariance(hist, total, sum)
}

// separability scores how far apart the two sides of a threshold sit.
func separability(lum []uint8, threshold int) float64 {
	var hist [256]int
	for _, v := range lum {
		hist[v]++
	}
	total := len(lum)
	if total == 0 {
		return 0
	}
	sum := 0.0
	for i, c := range hist {
		sum += float64(i) * float64(c)
	}
	wB := 0
	for t := 0; t <= threshold && t < 256; t++ {
		wB += hist[t]
	}
	wF := total - wB
	if wB == 0 || wF == 0 {
		return 0
	}
	sumB := 0.0
	for t := 0; t <= threshold && t < 256; t++ {
		sumB += float64(t) * float64(hist[t])
	}
	mB := sumB / float64(wB)
	mF := (sum - sumB) / float64(wF)
	between := (float64(wB) / float64(total)) * (float64(wF) / float64(total)) * (mB - mF) * (mB - mF)
	return between / totalVariance(hist, total, sum)
}

// totalVariance is the spread of the histogram around its mean, as a fraction of the
// pixels, so it can be compared with a between class variance.
func totalVariance(hist [256]int, total int, sum float64) float64 {
	if total == 0 {
		return 1
	}
	mean := sum / float64(total)
	v := 0.0
	for i, c := range hist {
		d := float64(i) - mean
		v += float64(c) * d * d
	}
	if v == 0 {
		return 1
	}
	return v / float64(total)
}

// topHat returns the small bright features of a plane: the plane minus its opening.
// The opening is the plane with everything smaller than the window removed, so what
// is left is only what is brighter than its surroundings — the reflective tape, and
// not the sunlit wall it is stuck to.
func topHat(lum []uint8, w, h, radius int) []uint8 {
	opened := dilate(erode(lum, w, h, radius), w, h, radius)
	out := make([]uint8, len(lum))
	for i, v := range lum {
		if v > opened[i] {
			out[i] = v - opened[i]
		}
	}
	return out
}

// erode replaces each pixel with the darkest of its window.
func erode(src []uint8, w, h, r int) []uint8 {
	tmp := make([]uint8, len(src))
	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			lo, hi := x-r, x+r
			if lo < 0 {
				lo = 0
			}
			if hi >= w {
				hi = w - 1
			}
			m := src[row+lo]
			for i := lo + 1; i <= hi; i++ {
				if v := src[row+i]; v < m {
					m = v
				}
			}
			tmp[row+x] = m
		}
	}
	out := make([]uint8, len(src))
	for y := 0; y < h; y++ {
		lo, hi := y-r, y+r
		if lo < 0 {
			lo = 0
		}
		if hi >= h {
			hi = h - 1
		}
		for x := 0; x < w; x++ {
			m := tmp[lo*w+x]
			for i := lo + 1; i <= hi; i++ {
				if v := tmp[i*w+x]; v < m {
					m = v
				}
			}
			out[y*w+x] = m
		}
	}
	return out
}

// dilate replaces each pixel with the brightest of its window.
func dilate(src []uint8, w, h, r int) []uint8 {
	tmp := make([]uint8, len(src))
	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			lo, hi := x-r, x+r
			if lo < 0 {
				lo = 0
			}
			if hi >= w {
				hi = w - 1
			}
			m := src[row+lo]
			for i := lo + 1; i <= hi; i++ {
				if v := src[row+i]; v > m {
					m = v
				}
			}
			tmp[row+x] = m
		}
	}
	out := make([]uint8, len(src))
	for y := 0; y < h; y++ {
		lo, hi := y-r, y+r
		if lo < 0 {
			lo = 0
		}
		if hi >= h {
			hi = h - 1
		}
		for x := 0; x < w; x++ {
			m := tmp[lo*w+x]
			for i := lo + 1; i <= hi; i++ {
				if v := tmp[i*w+x]; v > m {
					m = v
				}
			}
			out[y*w+x] = m
		}
	}
	return out
}

// localContrast is how much brighter a blob is than the band of pixels touching its
// outline. The tape is a reflector, so it is brighter than whatever it is stuck to,
// day or night. In daylight the tape itself is no brighter than a sunlit bin face: it
// is the black border printed around it that separates the two, and the band has to
// follow the outline to land on that border instead of the bin face.
func localContrast(lum []uint8, blob []int, minX, minY, maxX, maxY, w, h int) float64 {
	if len(blob) == 0 {
		return 0
	}
	sum := 0
	for _, p := range blob {
		sum += int(lum[p])
	}
	mean := float64(sum) / float64(len(blob))

	// A pixel belongs to the band if it is within margin of the outline but not part
	// of the blob. The bounding box corners of a triangle are bin face, many times
	// the area of its border, so they are deliberately left out.
	const margin = 2
	bw, bh := maxX-minX+1, maxY-minY+1
	mw, mh := bw+2*margin, bh+2*margin
	mask := make([]bool, mw*mh)
	for _, p := range blob {
		mask[(p/w-minY+margin)*mw+(p%w-minX+margin)] = true
	}

	ringSum, ringN := 0, 0
	for _, p := range blob {
		bx, by := p%w-minX+margin, p/w-minY+margin
		for dy := -margin; dy <= margin; dy++ {
			for dx := -margin; dx <= margin; dx++ {
				x, y := bx+dx, by+dy
				if x < 0 || y < 0 || x >= mw || y >= mh || mask[y*mw+x] {
					continue
				}
				fx, fy := x+minX-margin, y+minY-margin
				if fx < 0 || fy < 0 || fx >= w || fy >= h {
					continue
				}
				ringSum += int(lum[fy*w+fx])
				ringN++
			}
		}
	}
	if ringN == 0 {
		return 0
	}
	ring := float64(ringSum) / float64(ringN)
	if ring < 1 {
		ring = 1
	}
	return mean / ring
}

// candidate is one classified blob and the scores that came with it.
type candidate struct {
	Shape Shape
	Area  int
}

// findBlobs labels the bright regions of a frame and classifies each one.
//
// The work is done on the top hat of the frame: only what is brighter than its
// surroundings survives it, so the tape shows up whether the room is dark or sunlit.
//
// The filters are not applied here. The caller decides which blobs are worth
// reporting, and the exposure hunt scores frames on all of them.
func findBlobs(lum []uint8, work []uint8, w, h int, threshold int, opts DetectOptions) []candidate {
	seen := make([]bool, len(work))
	blobs := make([]candidate, 0, 4)

	for i := range work {
		if seen[i] || int(work[i]) <= threshold {
			continue
		}
		blob := floodFill(work, seen, w, h, i, threshold)
		if len(blob) < opts.MinArea {
			continue
		}
		shape, ok := classify(blob, w, lum)
		if !ok {
			continue
		}
		// A marker has to fit inside the top hat window (41 pixels across) or the
		// window would have removed it, so a blob that is clearly bigger than that
		// is a lit surface, not tape. A marker turned on the bin is wider across
		// than it is tall, hence the slack.
		const maxMarker = 2*topHatRadius + 5
		if shape.W > maxMarker || shape.H > maxMarker {
			continue
		}
		shape.Contrast = math.Round(localContrast(lum, blob, shape.X, shape.Y, shape.X+shape.W-1, shape.Y+shape.H-1, w, h)*100) / 100
		blobs = append(blobs, candidate{Shape: shape, Area: len(blob)})
	}
	return blobs
}

// keepShapes keeps the blobs that are worth reporting.
func keepShapes(blobs []candidate, opts DetectOptions) []Shape {
	shapes := make([]Shape, 0, 4)
	for _, c := range blobs {
		shape := c.Shape
		// A blob that does not look like the shape it was called, or that is not
		// brighter than what it is stuck to, is not a shape worth reporting. The
		// reason is logged, so a shape that is missing can be traced.
		event := log.Debug().
			Str("type", string(shape.Type)).
			Float64("confidence", shape.Confidence).
			Float64("match", shape.Match).
			Float64("saturation", shape.Saturation).
			Float64("contrast", shape.Contrast).
			Int("x", shape.X).
			Int("y", shape.Y).
			Int("w", shape.W).
			Int("h", shape.H).
			Int("area", shape.Area)
		switch {
		case shape.Match < opts.MinMatch:
			event.Float64("min_match", opts.MinMatch).Msg("Shape dropped: does not fit the shape it was called")
		case shape.Saturation < opts.MinSaturation:
			event.Float64("min_saturation", opts.MinSaturation).Msg("Shape dropped: not as bright as the brightest thing in the frame")
		case shape.Contrast < opts.MinContrast:
			event.Float64("min_contrast", opts.MinContrast).Msg("Shape dropped: not brighter than its surroundings")
		default:
			event.Msg("Shape detected")
			shapes = append(shapes, shape)
		}
	}

	sort.Slice(shapes, func(i, j int) bool { return shapes[i].Area > shapes[j].Area })
	if opts.MaxShapes > 0 && len(shapes) > opts.MaxShapes {
		shapes = shapes[:opts.MaxShapes]
	}
	return shapes
}

// drawShapes draws the outline of every reported shape on a copy of the frame, in a
// colour of its own, so a caller can see what was found and what was left out.
func drawShapes(frame image.Image, shapes []Shape) image.Image {
	out := imaging.Clone(frame)
	for _, s := range shapes {
		colour := shapeColour(s.Type)
		switch s.Type {
		case ShapeBox:
			drawRect(out, s.X, s.Y, s.W, s.H, colour, outlineThickness)
		case ShapeCircle:
			drawEllipse(out, s.X, s.Y, s.W, s.H, colour, outlineThickness)
		case ShapeTriangle:
			drawTriangle(out, s.X, s.Y, s.W, s.H, colour, outlineThickness)
		}
	}
	return out
}

func shapeColour(t ShapeType) color.NRGBA {
	switch t {
	case ShapeBox:
		return color.NRGBA{R: 0, G: 255, B: 0, A: 255}
	case ShapeCircle:
		return color.NRGBA{R: 0, G: 160, B: 255, A: 255}
	case ShapeTriangle:
		return color.NRGBA{R: 255, G: 80, B: 0, A: 255}
	}
	return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
}

// drawRect draws the border just outside the box, so the tape inside it still shows.
func drawRect(img *image.NRGBA, x, y, w, h int, c color.NRGBA, thickness int) {
	for i := -thickness; i < w+thickness; i++ {
		for t := 1; t <= thickness; t++ {
			setPixel(img, x+i, y-t, c)
			setPixel(img, x+i, y+h-1+t, c)
		}
	}
	for i := 0; i < h; i++ {
		for t := 1; t <= thickness; t++ {
			setPixel(img, x-t, y+i, c)
			setPixel(img, x+w-1+t, y+i, c)
		}
	}
}

// drawEllipse draws the ring just outside the disc, so the tape inside it still shows.
func drawEllipse(img *image.NRGBA, x, y, w, h int, c color.NRGBA, thickness int) {
	cx := float64(x) + float64(w-1)/2
	cy := float64(y) + float64(h-1)/2
	rx := float64(w-1)/2 + float64(thickness)/2
	ry := float64(h-1)/2 + float64(thickness)/2
	steps := 4 * (w + h)
	for i := 0; i <= steps; i++ {
		a := 2 * math.Pi * float64(i) / float64(steps)
		drawThick(img, int(cx+rx*math.Cos(a)), int(cy+ry*math.Sin(a)), c, thickness)
	}
}

// drawTriangle draws the outline just outside the triangle, so the tape inside it
// still shows.
func drawTriangle(img *image.NRGBA, x, y, w, h int, c color.NRGBA, thickness int) {
	out := float64(thickness) / 2
	apex := [2]float64{float64(x) + float64(w-1)/2, float64(y) - out}
	left := [2]float64{float64(x) - out, float64(y+h-1) + out}
	right := [2]float64{float64(x+w-1) + out, float64(y+h-1) + out}
	drawLine(img, apex, left, c, thickness)
	drawLine(img, left, right, c, thickness)
	drawLine(img, right, apex, c, thickness)
}

func drawLine(img *image.NRGBA, a, b [2]float64, c color.NRGBA, thickness int) {
	steps := int(math.Hypot(b[0]-a[0], b[1]-a[1]))
	if steps < 1 {
		steps = 1
	}
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		drawThick(img, int(a[0]+(b[0]-a[0])*t), int(a[1]+(b[1]-a[1])*t), c, thickness)
	}
}

// drawThick sets a pixel and the ones around it, so the outline is wide enough to see.
func drawThick(img *image.NRGBA, x, y int, c color.NRGBA, thickness int) {
	r := thickness / 2
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			setPixel(img, x+dx, y+dy, c)
		}
	}
}

// setPixel sets a pixel, ignoring the ones outside the image: the outline is drawn
// just outside the shape, which can be at the edge of the frame.
func setPixel(img *image.NRGBA, x, y int, c color.NRGBA) {
	b := img.Bounds()
	if x < b.Min.X || y < b.Min.Y || x >= b.Max.X || y >= b.Max.Y {
		return
	}
	img.SetNRGBA(x, y, c)
}

// floodFill gathers the 8-connected bright pixels starting at start.
func floodFill(lum []uint8, seen []bool, w, h int, start, threshold int) []int {
	seen[start] = true
	stack := []int{start}
	blob := make([]int, 0, 64)
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		blob = append(blob, p)
		x, y := p%w, p/w
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				if dx == 0 && dy == 0 {
					continue
				}
				nx, ny := x+dx, y+dy
				if nx < 0 || ny < 0 || nx >= w || ny >= h {
					continue
				}
				q := ny*w + nx
				if seen[q] || int(lum[q]) <= threshold {
					continue
				}
				seen[q] = true
				stack = append(stack, q)
			}
		}
	}
	return blob
}

// classify works out which shape a blob is by sweeping the angle it is viewed from and
// comparing the resulting silhouette against a box, a circle and a triangle.
func classify(blob []int, w int, lum []uint8) (Shape, bool) {
	minX, minY, maxX, maxY := blob[0]%w, blob[0]/w, blob[0]%w, blob[0]/w
	sumX, sumY := 0.0, 0.0
	for _, p := range blob {
		x, y := p%w, p/w
		if x < minX {
			minX = x
		}
		if x > maxX {
			maxX = x
		}
		if y < minY {
			minY = y
		}
		if y > maxY {
			maxY = y
		}
		sumX += float64(x)
		sumY += float64(y)
	}
	area := len(blob)
	if area == 0 {
		return Shape{}, false
	}
	// How much of the blob is as bright as the blob's own brightest pixel.
	// Reflective tape is lit evenly across the marker and blows the sensor out;
	// a blob that is bright in one corner and dim elsewhere is something else.
	peak := 0
	for _, p := range blob {
		if int(lum[p]) > peak {
			peak = int(lum[p])
		}
	}
	saturatedAt := int(0.9 * float64(peak))
	saturated := 0
	for _, p := range blob {
		if int(lum[p]) >= saturatedAt {
			saturated++
		}
	}
	saturation := float64(saturated) / float64(area)
	cx, cy := sumX/float64(area), sumY/float64(area)
	variation := radialVariation(blob, w, cx, cy)

	// Best score per template, taken over every viewing angle.
	scores := map[ShapeType]float64{
		ShapeBox:      math.Inf(1),
		ShapeCircle:   math.Inf(1),
		ShapeTriangle: math.Inf(1),
	}
	for deg := 0; deg < 180; deg += sweepStepDeg {
		chords, extent, ok := silhouette(blob, w, float64(deg)*math.Pi/180)
		if !ok {
			continue
		}
		fill := float64(area) / (chords.max * extent)
		// A blob cannot cover more than its own frame. On a small blob the longest
		// chord is cut short by pixel quantisation, so the fill reads a few percent
		// over 1, and the box would be penalised for fitting too well.
		if fill > 1 {
			fill = 1
		}
		plateau := chords.plateau()
		for _, t := range []ShapeType{ShapeBox, ShapeCircle, ShapeTriangle} {
			band := shapeBands[t]
			err := profileError(chords, t) +
				bandPenalty(fill, band.fillMin, band.fillMax) +
				bandPenalty(plateau, band.plateauMin, band.plateauMax) +
				bandPenalty(variation, band.variationMin, band.variationMax)
			if err < scores[t] {
				scores[t] = err
			}
		}
	}

	best, second := ShapeType(""), math.Inf(1)
	for _, t := range []ShapeType{ShapeBox, ShapeCircle, ShapeTriangle} {
		if scores[t] < second {
			best, second = t, scores[t]
		}
	}
	runnerUp := math.Inf(1)
	for _, t := range []ShapeType{ShapeBox, ShapeCircle, ShapeTriangle} {
		if t != best && scores[t] < runnerUp {
			runnerUp = scores[t]
		}
	}
	if best == "" || math.IsInf(second, 1) {
		return Shape{}, false
	}

	confidence := (runnerUp - second) / (runnerUp + second + 1e-9)
	if confidence < 0 {
		confidence = 0
	}
	if confidence > 1 {
		confidence = 1
	}

	// How well the blob actually fitted the shape it was called: 1 is a perfect fit,
	// 0 is nothing like it.
	match := 1 - second
	if match < 0 {
		match = 0
	}
	if match > 1 {
		match = 1
	}

	return Shape{
		Type:       best,
		Confidence: math.Round(confidence*100) / 100,
		Match:      math.Round(match*100) / 100,
		Saturation: math.Round(saturation*100) / 100,
		X:          minX,
		Y:          minY,
		W:          maxX - minX + 1,
		H:          maxY - minY + 1,
		Area:       area,
		CenterX:    math.Round(cx*100) / 100,
		CenterY:    math.Round(cy*100) / 100,
	}, true
}

// shapeBand is the range a shape's measurements fall in. The bands are ranges rather
// than exact values because a soft edged shape, or one the threshold has clipped, does
// not measure exactly what a clean shape does.
type shapeBand struct {
	fillMin, fillMax           float64
	plateauMin, plateauMax     float64
	variationMin, variationMax float64
}

// shapeBands says how each shape fills its own frame, how much of its silhouette sits
// at full width, and how much its outline wobbles with the angle.
var shapeBands = map[ShapeType]shapeBand{
	// A box fills its frame, is flat all the way across, and has four lobes.
	ShapeBox: {0.85, 1.0, 0.7, 1.0, 0.08, 0.17},
	// A disc fills three quarters of its frame, is only wide near its middle, and is
	// round enough that its outline barely changes with the angle.
	ShapeCircle: {0.70, 0.85, 0.30, 0.55, 0.0, 0.08},
	// A triangle fills half its frame, is never wide for long, and has three lobes.
	// A triangle the threshold has clipped at the tip fills more of its frame.
	ShapeTriangle: {0.43, 0.75, 0.0, 0.30, 0.17, 0.5},
}

// radialVariation measures how much the distance from the centre of a blob to its
// outline changes with the angle. A disc is round and barely changes, a square has four
// lobes, a triangle three.
func radialVariation(blob []int, w int, cx, cy float64) float64 {
	const bins = 24
	radius := make([]float64, bins)
	for i := range radius {
		radius[i] = -1
	}
	for _, p := range blob {
		dx, dy := float64(p%w)-cx, float64(p/w)-cy
		angle := math.Atan2(dy, dx)
		b := int((angle + math.Pi) / (2 * math.Pi) * bins)
		if b < 0 {
			b = 0
		}
		if b >= bins {
			b = bins - 1
		}
		if d := math.Hypot(dx, dy); d > radius[b] {
			radius[b] = d
		}
	}
	// Fill in directions the blob does not reach from its neighbours.
	for i := range radius {
		if radius[i] >= 0 {
			continue
		}
		left, right := -1, -1
		for j := i - 1; j >= 0; j-- {
			if radius[j] >= 0 {
				left = j
				break
			}
		}
		for j := i + 1; j < bins; j++ {
			if radius[j] >= 0 {
				right = j
				break
			}
		}
		switch {
		case left >= 0 && right >= 0:
			radius[i] = radius[left] + (radius[right]-radius[left])*float64(i-left)/float64(right-left)
		case left >= 0:
			radius[i] = radius[left]
		case right >= 0:
			radius[i] = radius[right]
		default:
			return 1
		}
	}

	mean := 0.0
	for _, v := range radius {
		mean += v
	}
	mean /= float64(bins)
	if mean == 0 {
		return 1
	}
	variance := 0.0
	for _, v := range radius {
		variance += (v - mean) * (v - mean)
	}
	return math.Sqrt(variance/float64(bins)) / mean
}

// bandPenalty scores how far a measurement sits outside the band a shape expects.
func bandPenalty(value, min, max float64) float64 {
	if value < min {
		return min - value
	}
	if value > max {
		return value - max
	}
	return 0
}

// silhouette slices a blob along a direction and returns the length of each slice.
type chords struct {
	values []float64
	max    float64
}

// plateau is the share of the slices that sit at nearly full width. A box keeps almost
// all of them, a disc only the ones near its middle.
func (c chords) plateau() float64 {
	if len(c.values) == 0 {
		return 0
	}
	full := 0
	for _, v := range c.values {
		if v >= 0.9 {
			full++
		}
	}
	return float64(full) / float64(len(c.values))
}

// silhouette cuts the blob into slices perpendicular to the given angle and returns the
// chord length of every slice.
func silhouette(blob []int, w int, angle float64) (chords, float64, bool) {
	sn, cs := math.Sin(angle), math.Cos(angle)
	tMin, tMax := math.Inf(1), math.Inf(-1)
	for _, p := range blob {
		x, y := float64(p%w), float64(p/w)
		t := -x*sn + y*cs
		if t < tMin {
			tMin = t
		}
		if t > tMax {
			tMax = t
		}
	}
	extent := tMax - tMin
	if extent <= 0 {
		return chords{}, 0, false
	}

	slices := int(extent) + 1
	if slices < 8 {
		slices = 8
	}
	if slices > 64 {
		slices = 64
	}
	minU := make([]float64, slices)
	maxU := make([]float64, slices)
	for i := range minU {
		minU[i] = math.Inf(1)
		maxU[i] = math.Inf(-1)
	}

	for _, p := range blob {
		x, y := float64(p%w), float64(p/w)
		t := -x*sn + y*cs
		u := x*cs + y*sn
		s := int((t - tMin) / extent * float64(slices-1))
		if s < 0 {
			s = 0
		}
		if s >= slices {
			s = slices - 1
		}
		if u < minU[s] {
			minU[s] = u
		}
		if u > maxU[s] {
			maxU[s] = u
		}
	}

	values := make([]float64, slices)
	maxLen := 0.0
	for i := range values {
		if maxU[i] < minU[i] {
			continue
		}
		values[i] = maxU[i] - minU[i]
		if values[i] > maxLen {
			maxLen = values[i]
		}
	}
	if maxLen <= 0 {
		return chords{}, 0, false
	}
	// Slices that caught no pixels at all are interpolated between their neighbours,
	// otherwise a rotated shape reads as if it had holes in it.
	for i := range values {
		if values[i] > 0 {
			continue
		}
		left, right := -1, -1
		for j := i - 1; j >= 0; j-- {
			if values[j] > 0 {
				left = j
				break
			}
		}
		for j := i + 1; j < len(values); j++ {
			if values[j] > 0 {
				right = j
				break
			}
		}
		switch {
		case left >= 0 && right >= 0:
			values[i] = values[left] + (values[right]-values[left])*float64(i-left)/float64(right-left)
		case left >= 0:
			values[i] = values[left]
		case right >= 0:
			values[i] = values[right]
		}
	}
	for i := range values {
		values[i] /= maxLen
	}
	return chords{values: values, max: maxLen}, extent, true
}

// profileError compares a silhouette against the ideal outline of a shape. The outer
// slices are skipped: a soft edged shape tapers there and every template does not.
//
// The ideal outline is measured over the whole silhouette though, so the skipped
// slices still count for where they sit in it. Cutting them off first would put a
// disc's arc against a half ellipse that does not reach zero at its ends, and the
// disc would fit the triangle better than the circle.
func profileError(c chords, t ShapeType) float64 {
	values := c.values
	n := len(values)
	if n == 0 {
		return 1
	}
	start, end := 0, n
	if margin := n / 10; margin > 0 && n-2*margin >= 4 {
		start, end = margin, n-margin
	}
	if t == ShapeTriangle {
		// A triangle reads as a straight ramp, whichever way up it is, so the test
		// is how straight the silhouette is rather than a fixed slope.
		return rampError(values[start:end])
	}
	sum := 0.0
	for i := start; i < end; i++ {
		s := float64(i) / float64(n-1)
		ideal := 1.0
		if t == ShapeCircle {
			d := 2*s - 1
			ideal = math.Sqrt(math.Max(0, 1-d*d))
		}
		d := values[i] - ideal
		sum += d * d
	}
	return math.Sqrt(sum / float64(end-start))
}

// rampError measures how far a silhouette is from a straight line.
func rampError(values []float64) float64 {
	n := len(values)
	if n < 2 {
		return 1
	}
	// Least squares fit of a straight line through the profile.
	var sx, sy, sxx, sxy float64
	for i, v := range values {
		x := float64(i)
		sx += x
		sy += v
		sxx += x * x
		sxy += x * v
	}
	den := float64(n)*sxx - sx*sx
	if den == 0 {
		return 1
	}
	slope := (float64(n)*sxy - sx*sy) / den
	intercept := (sy - slope*sx) / float64(n)
	sum := 0.0
	for i, v := range values {
		d := v - (intercept + slope*float64(i))
		sum += d * d
	}
	return math.Sqrt(sum / float64(n))
}

// Base64Image encodes an image as a JPEG data URL.
func Base64Image(img image.Image) string {
	if img == nil {
		return ""
	}
	data := new(bytes.Buffer)
	if err := imaging.Encode(data, img, imaging.JPEG); err != nil {
		return ""
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data.Bytes())
}

// DecodeImageData decodes a base64 encoded image. The data may be raw base64 or a
// data URL, which is what the service itself hands back in the "image" field.
func DecodeImageData(data string) (image.Image, error) {
	if data == "" {
		return nil, fmt.Errorf("no image data")
	}
	if i := strings.Index(data, ";base64,"); i >= 0 {
		data = data[i+len(";base64,"):]
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(data)
		if err != nil {
			raw, err = base64.URLEncoding.DecodeString(data)
			if err != nil {
				return nil, fmt.Errorf("failed to decode base64 image: %w", err)
			}
		}
	}
	img, err := imaging.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("failed to decode image: %w", err)
	}
	return img, nil
}

// doRequest sends a request, retrying once. The camera drops connections when it is
// busy taking frames, and a dropped connection is not a reason to fail the request.
func doRequest(req *http.Request) (*http.Response, error) {
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	var resp *http.Response
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err = client.Do(req)
		if err == nil {
			return resp, nil
		}
		log.Debug().Err(err).Msg("Snapshot fetch dropped, retrying")
		time.Sleep(250 * time.Millisecond)
	}
	return nil, err
}

// fetchImage downloads a camera snapshot.
func fetchImage(ctx context.Context, url string) (image.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := doRequest(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusInternalServerError {
		// The camera had no frame ready. Give it a moment and try once more.
		resp.Body.Close()
		time.Sleep(500 * time.Millisecond)
		if resp, err = doRequest(req); err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("camera returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes))
	if err != nil {
		return nil, err
	}
	if len(data) < 100 {
		return nil, fmt.Errorf("image size is %d bytes", len(data))
	}
	img, err := imaging.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to decode image: %w", err)
	}
	return img, nil
}
