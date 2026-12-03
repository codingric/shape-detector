package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
)

// ExposureCall is one HTTP call to the camera.
type ExposureCall struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    map[string]any    `json:"body"`
	Query   map[string]string `json:"query"`
}

// ExposureChannel is one value the service can move on the camera: the camera's
// exposure time, the brightness of its IR light, whatever the caller can set.
type ExposureChannel struct {
	Name     string       `json:"name"`
	Get      ExposureCall `json:"get"`
	Set      ExposureCall `json:"set"`
	Up       ExposureCall `json:"up"`
	Down     ExposureCall `json:"down"`
	ValueKey string       `json:"value_key"` // dotted path to the value in the read response
	Min      int          `json:"min"`
	Max      int          `json:"max"`
	Step     int          `json:"step"`
}

// ExposureSpec says how to read and change the camera. The endpoints, headers and
// bodies all come from the caller, so the camera can be a plain REST API, a custom
// service, or Home Assistant with a token in the headers.
type ExposureSpec struct {
	Channels []ExposureChannel `json:"channels"`
	Prepare  []ExposureCall    `json:"prepare"`
	Restore  []ExposureCall    `json:"restore"`
	SettleMS int               `json:"settle_ms"`
	Tries    int               `json:"tries"`
}

// ExposureInfo reports what the hunt did.
type ExposureInfo struct {
	Initial  map[string]int `json:"initial"`
	Final    map[string]int `json:"final"`
	Attempts int            `json:"attempts"`
	Adjusted bool           `json:"adjusted"`
	Score    float64        `json:"score"`
}

// exposureController drives the camera through the caller's spec.
type exposureController struct {
	spec   ExposureSpec
	client *http.Client
}

// captureFrame fetches a frame. When the caller supplied channels the camera is moved
// one step at a time, channel by channel, until it gets the best frame it can, and the
// camera is left where that frame was taken.
func captureFrame(ctx context.Context, url string, spec *ExposureSpec, score func(image.Image) float64) (image.Image, *ExposureInfo, error) {
	info := &ExposureInfo{Initial: map[string]int{}, Final: map[string]int{}}
	fetch := func() (image.Image, float64, error) {
		img, err := fetchImage(ctx, url)
		if err != nil {
			return nil, 0, err
		}
		return img, score(img), nil
	}

	if spec == nil || len(spec.Channels) == 0 {
		img, s, err := fetch()
		if err != nil {
			return nil, nil, err
		}
		info.Score = s
		return img, info, nil
	}

	ctrl := &exposureController{spec: *spec, client: &http.Client{Timeout: 10 * time.Second}}

	settle := time.Duration(spec.SettleMS) * time.Millisecond
	if settle <= 0 {
		settle = 800 * time.Millisecond
	}

	// Prepare calls run once before the hunt, e.g. to switch the camera out of
	// automatic exposure so the value we set is the one it uses, and any automatic
	// mode off so it is not adjusting while we are measuring.
	for _, prepare := range spec.Prepare {
		if _, err := ctrl.call(ctx, prepare, nil); err != nil {
			return nil, nil, fmt.Errorf("exposure prepare: %w", err)
		}
	}
	// Let the mode changes take effect before reading the current values.
	time.Sleep(settle)

	values := map[string]int{}
	for _, ch := range spec.Channels {
		v, err := ctrl.current(ctx, ch)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", ch.Name, err)
		}
		values[ch.Name] = v
	}
	info.Initial = copyValues(values)

	tries := spec.Tries
	if tries <= 0 {
		tries = 1
	}

	// The camera restarts its sensor when its settings change, so let it settle
	// before the first frame or that frame is worthless.
	time.Sleep(settle)

	best, bestScore, err := fetch()
	if err != nil {
		return nil, nil, err
	}

	for round := 1; round <= tries; round++ {
		info.Attempts = round
		improved := false
		for _, ch := range spec.Channels {
			base := values[ch.Name]
			for _, dir := range []int{1, -1} {
				target := ctrl.clamp(ch, base+dir*ctrl.step(ch))
				if target == base {
					continue
				}
				if err := ctrl.setTo(ctx, ch, target); err != nil {
					log.Warn().Err(err).Str("channel", ch.Name).Int("target", target).Msg("Exposure change failed")
					continue
				}
				time.Sleep(settle)
				img, s, err := fetch()
				if err != nil {
					log.Warn().Err(err).Msg("Frame fetch failed")
					continue
				}
				kept := s > bestScore
				log.Debug().
					Str("channel", ch.Name).
					Int("value", target).
					Float64("score", s).
					Float64("best", bestScore).
					Bool("kept", kept).
					Msg("Exposure frame scored")
				if kept {
					best, bestScore = img, s
					values[ch.Name] = target
					info.Adjusted = true
					improved = true
				}
				// Put the channel back where the best frame was taken, so the next
				// step starts from the same place.
				if err := ctrl.setTo(ctx, ch, values[ch.Name]); err != nil {
					log.Warn().Err(err).Str("channel", ch.Name).Msg("Could not reset channel")
				}
			}
		}
		if !improved {
			break
		}
	}

	// Leave the camera where the best frame was taken.
	for _, ch := range spec.Channels {
		if err := ctrl.setTo(ctx, ch, values[ch.Name]); err != nil {
			log.Warn().Err(err).Str("channel", ch.Name).Msg("Could not restore channel")
		}
	}
	info.Final = copyValues(values)
	info.Score = bestScore

	// Put the camera back the way the caller found it.
	for _, restore := range spec.Restore {
		if _, err := ctrl.call(ctx, restore, nil); err != nil {
			log.Warn().Err(err).Msg("Exposure restore failed")
		}
	}

	return best, info, nil
}

func copyValues(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// current reads one channel's current value.
func (e *exposureController) current(ctx context.Context, ch ExposureChannel) (int, error) {
	if ch.Get.URL == "" {
		return 0, fmt.Errorf("channel %s has no get endpoint", ch.Name)
	}
	out, err := e.call(ctx, ch.Get, nil)
	if err != nil {
		return 0, err
	}
	key := ch.ValueKey
	if key == "" {
		key = "exposure"
	}
	v, ok := lookupPath(out, key)
	if !ok {
		return 0, fmt.Errorf("no value at %q in the %s response", key, ch.Name)
	}
	switch n := v.(type) {
	case float64:
		return int(n), nil
	case string:
		// Home Assistant reports an entity state as text.
		i, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return 0, fmt.Errorf("value at %q is not a number: %q", key, n)
		}
		return i, nil
	}
	return 0, fmt.Errorf("value at %q is not a number", key)
}

// setTo moves a channel to a value, using its absolute setter when it has one.
func (e *exposureController) setTo(ctx context.Context, ch ExposureChannel, target int) error {
	if ch.Set.URL != "" {
		_, err := e.call(ctx, ch.Set, &target)
		return err
	}
	// No absolute setter: walk there with the relative calls.
	cur, err := e.current(ctx, ch)
	if err != nil {
		return err
	}
	step := e.step(ch)
	for cur < target {
		if _, err := e.relative(ctx, ch, true); err != nil {
			return err
		}
		cur += step
	}
	for cur > target {
		if _, err := e.relative(ctx, ch, false); err != nil {
			return err
		}
		cur -= step
	}
	return nil
}

// relative nudges a channel one step up or down.
func (e *exposureController) relative(ctx context.Context, ch ExposureChannel, up bool) (int, error) {
	call := ch.Down
	if up {
		call = ch.Up
	}
	if call.URL == "" {
		return 0, fmt.Errorf("channel %s has no %s endpoint", ch.Name, map[bool]string{true: "up", false: "down"}[up])
	}
	if _, err := e.call(ctx, call, nil); err != nil {
		return 0, err
	}
	return e.current(ctx, ch)
}

func (e *exposureController) step(ch ExposureChannel) int {
	if ch.Step <= 0 {
		return 1
	}
	return ch.Step
}

func (e *exposureController) clamp(ch ExposureChannel, v int) int {
	// No bounds at all when both are zero; otherwise both apply, including a
	// negative minimum such as the camera's contrast, which runs from -2 to 2.
	if ch.Min == 0 && ch.Max == 0 {
		return v
	}
	if v < ch.Min {
		v = ch.Min
	}
	if v > ch.Max {
		v = ch.Max
	}
	return v
}

// call performs one HTTP call and decodes the JSON response.
func (e *exposureController) call(ctx context.Context, c ExposureCall, value *int) (map[string]any, error) {
	method := c.Method
	if method == "" {
		method = http.MethodGet
	}
	url := c.URL
	if len(c.Query) > 0 {
		query := neturl.Values{}
		for k, v := range c.Query {
			query.Set(k, substituteValue(v, value))
		}
		url += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	if c.Body != nil {
		payload := map[string]any{}
		for k, v := range c.Body {
			s, ok := v.(string)
			if !ok || !strings.Contains(s, "{{value}}") {
				payload[k] = v
				continue
			}
			if s == "{{value}}" {
				// A whole placeholder becomes the number itself, not its text.
				if value != nil {
					payload[k] = float64(*value)
				} else {
					payload[k] = float64(0)
				}
				continue
			}
			payload[k] = substituteValue(s, value)
		}
		buf, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(buf))
		req.ContentLength = int64(len(buf))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(buf)), nil
		}
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("exposure call to %s returned %s", c.URL, resp.Status)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		// A call that only sets something often answers with nothing.
		return map[string]any{}, nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("exposure call to %s did not return JSON: %w", c.URL, err)
	}
	// A reply does not have to be an object: Home Assistant answers a service call
	// with a list.
	obj, _ := out.(map[string]any)
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, nil
}

// do sends a request, retrying once. The camera drops connections when it is busy
// taking frames, and a dropped connection is not a reason to fail the whole request.
// A refused connection is not worth waiting for: nothing is listening there.
func (e *exposureController) do(req *http.Request) (*http.Response, error) {
	resp, err := e.client.Do(req)
	if err == nil {
		return resp, nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil, err
	}
	log.Debug().Err(err).Msg("Exposure call dropped, retrying")
	time.Sleep(250 * time.Millisecond)
	return e.client.Do(req)
}

// substituteValue replaces a {{value}} placeholder with the current exposure value.
func substituteValue(s string, value *int) string {
	replacement := "0"
	if value != nil {
		replacement = strconv.Itoa(*value)
	}
	return strings.ReplaceAll(s, "{{value}}", replacement)
}

// lookupPath walks a dotted path through a decoded JSON object.
func lookupPath(obj map[string]any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	var cur any = obj
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}
