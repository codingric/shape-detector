package main

import (
	"flag"
	"os"
	"strings"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/codingric/shape-detector/server"
)

// logLevel reads the log level from the environment, so it can be changed without a
// new image: LOG_LEVEL=debug turns on the debug logs, trace turns on everything.
func logLevel() zerolog.Level {
	raw := strings.TrimSpace(os.Getenv("LOG_LEVEL"))
	if raw == "" {
		return zerolog.InfoLevel
	}
	level, err := zerolog.ParseLevel(strings.ToLower(raw))
	if err != nil {
		log.Warn().Str("level", raw).Err(err).Msg("Unusable LOG_LEVEL, using info")
		return zerolog.InfoLevel
	}
	return level
}

func main() {
	zerolog.SetGlobalLevel(logLevel())
	var port string
	flag.StringVar(&port, "port", "8080", "Port to listen on")
	flag.Parse()
	log.Info().Str("log_level", zerolog.GlobalLevel().String()).Msg("Log level")
	if err := server.StartServer(port); err != nil {
		log.Fatal().Err(err).Msg("Server error")
	}
}
