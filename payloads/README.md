# Sample payloads

Request bodies to post to the service. Start the service first:

```sh
go run ./cmd/main.go -port 8080
```

Then post one:

```sh
curl -X POST localhost:8080/detect -d @payloads/detect-esphome.json
```

Or post them all and see what comes back:

```sh
./payloads/post.sh                 # against localhost:8080
./payloads/post.sh http://host:8080
```

## `/detect` — find the tape shapes

| File | What it does |
|---|---|
| `detect-simple.json` | Just the camera URL. The service works out that it is an ESPHome camera and hunts for the best exposure by itself. |
| `detect-expect.json` | The URL plus `expect`, so the hunt knows which shapes to look for. |
| `detect-ir-on.json` | Turns the IR light on at full brightness, then hunts the exposure. Expects all three shapes. |
| `detect-esphome.json` | The full camera spec: exposure time **and** IR LED brightness, switching the camera out of automatic exposure first and back again afterwards. Points at `seeed-bincam`. |
| `detect-homeassistant.json` | The same hunt driven through Home Assistant, with a bearer token. Replace `YOUR_HA_TOKEN` and the host. |
| `detect-all-shapes-inline.json` | A real night frame with a square, a triangle and a disc, sent inline as base64. Needs no camera. |
| `detect-square-only-inline.json` | A real night frame with one square of tape, inline. |
| `detect-day-inline.json` | A real daylight frame, inline. The sun has washed the tape out, so this reports no shapes — that is the safe answer, and what the test asserts. |
| `detect-day-short-exposure-inline.json` | The same daylight scene at a short exposure, where the tape does separate from the sunlit bin face. Still reports no shapes today; it is the frame to work on when the daylight detector gets built. |

## Notes

- **The camera does not need a spec.** Point `url` at an ESPHome camera — an ESP32 camera
  running ESPHome serves its snapshot on port 8081 and its entities on port 80 — and the
  service works out for itself how to drive it: it hunts through the exposure time, the
  IR light and the contrast, keeps the frame where the tape comes out best, and puts the
  camera back the way it was found. A camera that is not an ESPHome device is used as it
  is: one frame, no hunt.
- `detect-esphome.json`, `detect-ir-on.json` and `detect-homeassistant.json` **move the
  camera**: they change its exposure and its IR LED, and put the mode back when they are
  done. The camera has to be on the same network, and nothing else should be using it at
  the same time.
- `detect-homeassistant.json` needs the entity ids Home Assistant actually created.
  ESPHome names them `number.aec` and `light.ir_led` unless the device has a friendly
  name, in which case they are `number.bins_aec` and so on.
- The inline payloads carry a whole frame as base64, so they are big files. They are
  handy for testing a service that cannot reach the camera.
- The log level comes from the `LOG_LEVEL` environment variable: `LOG_LEVEL=debug` makes
  the service log every blob it classifies and every frame the hunt scores.
