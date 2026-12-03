package server

import (
	"encoding/json"
	"net/http"

	"github.com/codingric/shape-detector/service"
	"github.com/rs/zerolog/log"
)

// DetectRequest asks for the reflective tape shapes in a frame.
type DetectRequest struct {
	Url           string                `json:"url"`
	Image         string                `json:"image"`
	Exposure      *service.ExposureSpec `json:"exposure"`
	MinArea       int                   `json:"min_area"`
	Level         float64               `json:"level"`
	MaxShapes     int                   `json:"max_shapes"`
	MinMatch      float64               `json:"min_match"`
	MinSaturation *float64              `json:"min_saturation"`
	MinContrast   float64               `json:"min_contrast"`
	Crop          *service.CropRect     `json:"crop"`
	ContrastBoost float64               `json:"contrast_boost"`
	Sharpen       float64               `json:"sharpen"`
	Expect        []string              `json:"expect"`
}

type DetectResponse struct {
	Shapes    []service.Shape       `json:"shapes"`
	Detected  []string              `json:"detected"`
	Exposure  *service.ExposureInfo `json:"exposure,omitempty"`
	Threshold int                   `json:"threshold"`
	Contrast  float64               `json:"contrast"`
	Image     string                `json:"image"`
}

// DetectHandler finds every piece of reflective tape in a frame and reports its shape.
func DetectHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	submitted := DetectRequest{}
	if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
		log.Error().Err(err).Msg("Request error")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	log.Info().Str("url", submitted.Url).Msg("Detect request")

	expect := make([]service.ShapeType, 0, len(submitted.Expect))
	for _, e := range submitted.Expect {
		expect = append(expect, service.ShapeType(e))
	}

	// A saturation that was not asked for is left to the service's default.
	saturation := -1.0
	if submitted.MinSaturation != nil {
		saturation = *submitted.MinSaturation
	}

	result, err := service.Detect(r.Context(), submitted.Url, submitted.Image, submitted.Exposure, service.DetectOptions{
		MinArea:       submitted.MinArea,
		Level:         submitted.Level,
		MaxShapes:     submitted.MaxShapes,
		MinMatch:      submitted.MinMatch,
		MinSaturation: saturation,
		MinContrast:   submitted.MinContrast,
		Crop:          submitted.Crop,
		ContrastBoost: submitted.ContrastBoost,
		Sharpen:       submitted.Sharpen,
		Expect:        expect,
	})
	if err != nil {
		log.Error().Err(err).Msg("Detect error")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	response := DetectResponse{
		Shapes:    result.Shapes,
		Detected:  result.Detected,
		Exposure:  result.Exposure,
		Threshold: result.Threshold,
		Contrast:  result.Contrast,
		Image:     service.Base64Image(result.Image),
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Error().Err(err).Msg("Response error")
		return
	}
	log.Info().Int("shapes", len(result.Shapes)).Msg("Detect response sent")
}

func StartServer(port string) error {
	http.HandleFunc("/detect", DetectHandler)
	log.Info().Str("port", port).Msg("Started server")
	return http.ListenAndServe(":"+port, nil)
}
