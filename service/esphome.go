package service

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/rs/zerolog/log"
)

// The ESPHome camera.
//
// An ESP32 camera running ESPHome serves its snapshot on port 8081 and the entities
// that drive it on the ordinary web server, usually on port 80. The service works out
// for itself how to drive such a camera: it asks the web server what the exposure
// time, the IR light and the contrast are, and moves them until the frame comes out
// where the reflective tape is best seen.
//
// The camera is named by its snapshot URL, and the web server is the same host
// without the port — http://camera:8081/ is driven at http://camera/.

const (
	// The ranges the camera's own entities allow.
	espHomeAECMin       = 60
	espHomeAECMax       = 1200
	espHomeAECStep      = 200
	espHomeIRMin        = 0
	espHomeIRMax        = 255
	espHomeIRStep       = 85
	espHomeContrastMin  = -2
	espHomeContrastMax  = 2
	espHomeContrastStep = 1
	// How long the camera is given to settle after a change, and how many rounds
	// the hunt makes over the channels.
	espHomeSettleMS = 800
	espHomeTries    = 2
)

// espHomeSpec works out how to drive an ESPHome camera from its snapshot URL. It
// returns nil when the camera does not answer like an ESPHome device, and the
// service then takes a single frame.
func espHomeSpec(ctx context.Context, snapshotURL string) *ExposureSpec {
	for _, base := range espHomeBases(snapshotURL) {
		if spec := espHomeSpecAt(ctx, base); spec != nil {
			return spec
		}
	}
	log.Debug().Str("url", snapshotURL).Msg("Camera does not answer like an ESPHome device")
	return nil
}

// espHomeSpecAt works out the exposure spec for the ESPHome web server at base.
func espHomeSpecAt(ctx context.Context, base string) *ExposureSpec {
	ctrl := &exposureController{client: &http.Client{Timeout: 10 * time.Second}}

	// One entity answering with a number is enough to know this is an ESPHome
	// device. The rest are asked for as well, so a camera without an IR light
	// still works.
	_, aec, aecOK := espHomeNumberEntity(ctx, ctrl, base+"number/aec", "value")
	irEntity, ir, irOK := espHomeNumberEntity(ctx, ctrl, base+"light/ir_led", "brightness")
	_, contrast, contrastOK := espHomeNumberEntity(ctx, ctrl, base+"number/contrast", "value")
	if !aecOK && !irOK && !contrastOK {
		return nil
	}

	spec := &ExposureSpec{SettleMS: espHomeSettleMS, Tries: espHomeTries}

	// All automatic modes are switched off for the hunt so the camera is not still
	// adjusting while we are measuring exposure scores, and put back the way they
	// were afterwards. The mode restores come last, after any numeric value has
	// been written back while the camera is still in manual.
	var restoreModes []ExposureCall

	// The exposure time is only used when the camera is out of automatic mode.
	if _, ok := espHomeEntity(ctx, ctrl, base+"select/aec_mode"); ok {
		spec.Prepare = append(spec.Prepare, ExposureCall{
			URL:    base + "select/aec_mode/set",
			Method: http.MethodPost,
			Query:  map[string]string{"option": "Manual"},
		})
		restoreModes = append(restoreModes, ExposureCall{
			URL:    base + "select/aec_mode/set",
			Method: http.MethodPost,
			Query:  map[string]string{"option": "Auto"},
		})
	}

	// Automatic gain would keep adjusting while we measure; hold it still.
	if ent, ok := espHomeEntity(ctx, ctrl, base+"select/agc_mode"); ok {
		spec.Prepare = append(spec.Prepare, ExposureCall{
			URL:    base + "select/agc_mode/set",
			Method: http.MethodPost,
			Query:  map[string]string{"option": "Manual"},
		})
		restoreModes = append(restoreModes, ExposureCall{
			URL:    base + "select/agc_mode/set",
			Method: http.MethodPost,
			Query:  map[string]string{"option": modeState(ent, "Auto")},
		})
	}

	if aecOK {
		spec.Channels = append(spec.Channels, ExposureChannel{
			Name:     "aec",
			Get:      ExposureCall{URL: base + "number/aec"},
			Set:      ExposureCall{URL: base + "number/aec/set", Method: http.MethodPost, Query: map[string]string{"value": "{{value}}"}},
			ValueKey: "value",
			Min:      espHomeAECMin,
			Max:      espHomeAECMax,
			Step:     espHomeAECStep,
		})
		spec.Restore = append(spec.Restore, ExposureCall{
			URL:    base + "number/aec/set",
			Method: http.MethodPost,
			Query:  map[string]string{"value": strconv.Itoa(aec)},
		})
	}

	if irOK {
		// The tape only shines when the IR light is on, so it goes on for the
		// hunt and is put back the way it was afterwards.
		spec.Prepare = append(spec.Prepare, ExposureCall{
			URL:    base + "light/ir_led/turn_on",
			Method: http.MethodPost,
			Query:  map[string]string{"brightness": strconv.Itoa(espHomeIRMax)},
		})
		spec.Channels = append(spec.Channels, ExposureChannel{
			Name:     "ir",
			Get:      ExposureCall{URL: base + "light/ir_led"},
			Set:      ExposureCall{URL: base + "light/ir_led/turn_on", Method: http.MethodPost, Query: map[string]string{"brightness": "{{value}}"}},
			ValueKey: "brightness",
			Min:      espHomeIRMin,
			Max:      espHomeIRMax,
			Step:     espHomeIRStep,
		})
		on, _ := irEntity["state"].(string)
		if on == "ON" {
			spec.Restore = append(spec.Restore, ExposureCall{
				URL:    base + "light/ir_led/turn_on",
				Method: http.MethodPost,
				Query:  map[string]string{"brightness": strconv.Itoa(ir)},
			})
		} else {
			spec.Restore = append(spec.Restore, ExposureCall{
				URL:    base + "light/ir_led/turn_off",
				Method: http.MethodPost,
			})
		}
	}

	if contrastOK {
		spec.Channels = append(spec.Channels, ExposureChannel{
			Name:     "contrast",
			Get:      ExposureCall{URL: base + "number/contrast"},
			Set:      ExposureCall{URL: base + "number/contrast/set", Method: http.MethodPost, Query: map[string]string{"value": "{{value}}"}},
			ValueKey: "value",
			Min:      espHomeContrastMin,
			Max:      espHomeContrastMax,
			Step:     espHomeContrastStep,
		})
		spec.Restore = append(spec.Restore, ExposureCall{
			URL:    base + "number/contrast/set",
			Method: http.MethodPost,
			Query:  map[string]string{"value": strconv.Itoa(contrast)},
		})
	}

	spec.Restore = append(spec.Restore, restoreModes...)

	log.Info().
		Str("camera", base).
		Int("channels", len(spec.Channels)).
		Msg("ESPHome camera found, the exposure will be hunted")
	return spec
}

// modeState is a mode select's current setting, falling back to def when unknown.
func modeState(ent map[string]any, def string) string {
	if v, ok := ent["state"].(string); ok && v != "" {
		return v
	}
	if v, ok := ent["value"].(string); ok && v != "" {
		return v
	}
	return def
}

// espHomeBases are the places the ESPHome web server may be: the same host as the
// snapshot without the port — that is where an ESPHome camera serves its entities —
// and the snapshot's own host and port, for a camera that serves both from one port.
func espHomeBases(snapshotURL string) []string {
	u, err := url.Parse(snapshotURL)
	if err != nil || u.Host == "" {
		return nil
	}
	bases := []string{u.Scheme + "://" + u.Hostname() + "/"}
	if u.Port() != "" && u.Port() != "80" && u.Port() != "443" {
		bases = append(bases, u.Scheme+"://"+u.Host+"/")
	}
	return bases
}

// espHomeEntity asks the camera about one of its entities.
func espHomeEntity(ctx context.Context, ctrl *exposureController, entityURL string) (map[string]any, bool) {
	out, err := ctrl.call(ctx, ExposureCall{URL: entityURL}, nil)
	if err != nil {
		log.Debug().Err(err).Str("entity", entityURL).Msg("Camera has no such entity")
		return nil, false
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// espHomeNumberEntity asks the camera about one of its entities and reads the
// number it holds.
func espHomeNumberEntity(ctx context.Context, ctrl *exposureController, entityURL, key string) (map[string]any, int, bool) {
	entity, ok := espHomeEntity(ctx, ctrl, entityURL)
	if !ok {
		return nil, 0, false
	}
	v, ok := espHomeNumber(entity, key)
	if !ok {
		return nil, 0, false
	}
	return entity, v, true
}

// espHomeNumber reads a number out of an entity's reply. The camera reports some
// of its values as text.
func espHomeNumber(entity map[string]any, key string) (int, bool) {
	v, ok := lookupPath(entity, key)
	if !ok {
		return 0, false
	}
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
