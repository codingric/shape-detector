package server

import (
	"encoding/json"
	"net/http"

	"github.com/codingric/shape-detector/service"
	"github.com/rs/zerolog/log"
)

type AnalyzeRequest struct {
	Url   string        `json:"url"`
	Image string        `json:"image"`
	Zones []AnalyzeZone `json:"zones"`
}

type AnalyzeZone struct {
	Coords    [4]int `json:"coords"`
	Name      string `json:"name"`
	Threshold int    `json:"threshold"`
}

type AnalyzeResponse struct {
	Detections map[string]bool `json:"detections"`
	Image      string          `json:"image"`
}

// DetectRequest asks for the reflective tape shapes in a frame.
type DetectRequest struct {
	Url           string                `json:"url"`
	Image         string                `json:"image"`
	Exposure      *service.ExposureSpec `json:"exposure"`
	MinArea       int                   `json:"min_area"`
	Level         float64               `json:"level"`
	MaxShapes     int                   `json:"max_shapes"`
	MinMatch      float64               `json:"min_match"`
	MinSaturation float64               `json:"min_saturation"`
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

func AnalyzeHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	submitted := AnalyzeRequest{}
	err := json.NewDecoder(r.Body).Decode(&submitted)
	if err != nil {
		log.Error().Err(err).Msg("Request error")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	log.Info().Str("url", submitted.Url).Int("zones", len(submitted.Zones)).Msg("Request decoded")

	zones := make([]service.IAZone, len(submitted.Zones))
	for i, zone := range submitted.Zones {
		zones[i] = service.IAZone{
			X1:        zone.Coords[0],
			Y1:        zone.Coords[1],
			X2:        zone.Coords[2],
			Y2:        zone.Coords[3],
			Name:      zone.Name,
			Threshold: zone.Threshold,
		}
	}
	svc := service.NewImageService(r.Context(), submitted.Url, submitted.Image, zones...)
	detections, err := svc.Analyze()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	response := AnalyzeResponse{Detections: detections, Image: svc.Base64()}
	err = json.NewEncoder(w).Encode(response)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Info().Interface("response", response).Msg("Response sent")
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

	result, err := service.Detect(r.Context(), submitted.Url, submitted.Image, submitted.Exposure, service.DetectOptions{
		MinArea:       submitted.MinArea,
		Level:         submitted.Level,
		MaxShapes:     submitted.MaxShapes,
		MinMatch:      submitted.MinMatch,
		MinSaturation: submitted.MinSaturation,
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
		Image:     service.Base64Image(result.Mask),
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Error().Err(err).Msg("Response error")
		return
	}
	log.Info().Int("shapes", len(result.Shapes)).Msg("Detect response sent")
}

func MaskedHandler(w http.ResponseWriter, r *http.Request) {
	submitted := AnalyzeRequest{}
	err := json.NewDecoder(r.Body).Decode(&submitted)
	if err != nil {
		log.Error().Err(err).Msg("Request error")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	zones := make([]service.IAZone, len(submitted.Zones))
	for i, zone := range submitted.Zones {
		zones[i] = service.IAZone{
			X1:        zone.Coords[0],
			Y1:        zone.Coords[1],
			X2:        zone.Coords[2],
			Y2:        zone.Coords[3],
			Name:      zone.Name,
			Threshold: zone.Threshold,
		}
	}
	svc := service.NewImageService(r.Context(), submitted.Url, submitted.Image, zones...)
	_, err = svc.Analyze()
	if err != nil {
		log.Error().Err(err).Msg("Analyze error")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
	err = svc.WriteTo(w)
	if err != nil {
		log.Error().Err(err).Msg("Failed to write image")
		return
	}

	log.Info().Msg("Masked image sent")
}

func StartServer(port string) error {
	http.HandleFunc("/analyze", AnalyzeHandler)
	http.HandleFunc("/masked", MaskedHandler)
	http.HandleFunc("/detect", DetectHandler)
	log.Info().Str("port", port).Msg("Started server")
	return http.ListenAndServe(":"+port, nil)
}
