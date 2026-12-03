# AGENTS.md

## What this program is

A Go HTTP service for a **smart bin rack**. A camera watches bins standing in fixed,
known positions. Each bin carries a piece of **IR-reflective tape** — a square, a
triangle, a disc — and the camera emits IR light, the tape returns it to the lens, so
the tape shows up as a bright shape in the frame.

The service answers *what shape is the tape in this frame*, and how sure it is about it.

- The request carries a **URL of a camera snapshot** → the service downloads it.
- The frame is flattened to a luminance plane and only what is **brighter than its
  surroundings** is kept — the top hat, so the tape survives whether the room is dark
  or sunlit.
- The bright pixels are grouped into blobs, and each blob is compared against a box, a
  circle and a triangle.
- The response says which shapes were found, where they are in the frame, and how sure
  the service is about each one.

```
camera snapshot (URL)  ──▶ luminance ──▶ top hat ──▶ threshold ──▶ blobs ──▶ classify
                                                                                    │
                  { "shapes": [...], "detected": ["box", "circle"] } ◀── confidence
```

## Layout

| Path | Role |
|---|---|
| `cmd/main.go` | Entry point. `-port` flag (default `8080`), sets the zerolog global level from `LOG_LEVEL`, calls `server.StartServer`. |
| `server/server.go` | HTTP layer. `POST /detect` → JSON. Decodes the request, calls the service, writes the shapes back. |
| `service/detect.go` | Shape detection. Otsu thresholding, connected components, and the box/circle/triangle classifier behind `POST /detect`. |
| `service/esphome.go` | The ESPHome camera. Works out what the camera can be driven with, and builds the exposure spec for the hunt. |
| `service/exposure.go` | Camera exposure control. The caller-supplied exposure spec, the HTTP driver behind it, and the hunt for the frame with the best score. |
| `payload-shapes.json` | Example `/detect` request body, driving the exposure through the camera's own API. |
| `payloads/` | More request bodies to post, with a `README.md` and a `post.sh` that runs them all against a running server. |
| `fixtures/` | Real frames from the camera: `bins_night_square_only.jpg` (one square of tape), `bins_night_all_shapes.jpg` (a square, a triangle and a disc), and the daylight pair `bins_day_autexposure.jpg` (the camera's own exposure, where the sun has washed the tape out) and `bins_day_short_exposure.jpg` (the same scene at AEC 80). The tests use them and skip if they are missing. |
| `Dockerfile` | Multi-stage Alpine build → single static binary, `EXPOSE 8080`. |
| `.github/workflows/docker-publish.yml` | On push to `main`, builds and pushes the `linux/arm64` image to GHCR. |
| `.github/agents/go-code-review.agent.md` | A code-review agent definition. Keep it in sync when the service's shape changes. |
| `manifest.yaml` | Kubernetes Service: port 80 → targetPort 8080. |

## HTTP API

One endpoint: `POST /detect`. It takes a camera snapshot (by URL or inline), finds the
reflective tape in it, and reports the shapes. See "Shape detection" below for the
request and the response.

## Logging

The log level comes from the **`LOG_LEVEL` environment variable** — `trace`, `debug`,
`info` (the default), `warn`, `error`. An unusable value falls back to `info` and says
so in the log. The level is read once at startup, so changing it means a restart.

At `debug` the service logs every blob it classifies: the shape it was called, its
confidence, match, saturation and contrast, where it is in the frame and how big it is
— and, when a blob was dropped, which filter dropped it and what the limit was. The
exposure hunt logs every frame it scores: the channel, the value it set, the score and
whether that frame was kept.

The exposure spec is **never logged** — it carries the caller's credentials.

## Shape detection — `POST /detect`

The service looks at the whole frame: *what shape is the reflective tape in this
frame* — no zones, so no misalignment to tune.

Request body:

```json
{
  "url": "http://seeed-bincam:8081/",
  "min_area": 110,
  "crop": { "x0": 215, "y0": 253, "x1": 621, "y1": 350 },
  "exposure": { "...": "see below" }
}
```

- `url` — camera snapshot URL.
- `image` — the frame inline, base64. Raw base64 or a `data:image/jpeg;base64,...` data
  URL both work; the value the service returns in its own `image` field can be fed
  straight back in. **When `image` is set, `url` is not fetched at all** — and on
  `/detect` there is no exposure to hunt for, because there is no camera to re-shoot.
- `min_area` — smallest blob to report, in pixels. Default 110. A tape triangle seen at a distance is about 110 pixels.
- `level` — optional fixed brightness threshold (0..1). Omit it and the service reads the
  frame at a few thresholds of its own and keeps the one that shows the most tape.
- `max_shapes` — most shapes to report. Default 20.
- `min_match` — how well a blob has to fit the shape it was called to be reported.
  Default 0.5. A blob that fits nothing well is not a shape.
- `min_saturation` — how much of a blob has to be as bright as the blob's own brightest
  pixel to be reported. Default 0, which turns the filter off. The tape is lit unevenly
  — it has a hot core and a soft edge — and a light in the room can be brighter than the
  tape, so this filter used to throw away real tape. The match and contrast filters do
  the work of telling tape from junk.
- `min_contrast` — how much brighter a blob has to be than the band of pixels touching
  its outline to be reported. Default 1.45. The tape is a reflector, so it stands out from
  whatever it is stuck to: about 2.4–3.1× at night. In daylight the tape itself is no
  brighter than a sunlit bin face, and it is the small black border printed around it
  that separates the two; the band follows the outline to land on that border, so a
  bordered marker reads about 1.5× in daylight. `min_contrast` cannot be set to 0 through
  the request to disable the filter; omit it.
- `crop` — optional `{"x0","y0","x1","y1"}` rectangle in pixels (x1/y1 exclusive,
  clamped to the image; empty or off-image means the whole frame). The region is
  everything: it is the region scored when choosing and adjusting exposure (so other
  bright objects in the snapshot cannot skew the pick), it is the region searched for
  shapes, it is what is contrast-boosted/sharpened, and it is what comes back in
  `image`. `shapes[].x/y`, `center_x`/`center_y` are relative to the cropped frame, and
  `shapes[].x/y` is bounded by the crop. Keep all the markers inside it.
- `contrast_boost` — optional percentage contrast added to the (cropped) frame before
  the shape search. `0` (off) by default. A reasonable value is `15`. Lifts a weak
  marker (a small triangle) clear of its background, but pushed too far it merges a
  marker with what surrounds it, so keep it modest. `min_contrast` still applies
  afterwards.
- `sharpen` — optional sharpening sigma applied to the (cropped) frame before the shape
  search. `0` (off) by default. A reasonable value is `0.5`.
- `expect` — the shapes the caller expects, e.g. `["box", "circle", "triangle"]`. This is
  what the exposure hunt optimises for, so set it when you know what the bins carry.
- `exposure` — optional. See "Camera exposure" below.

Response body:

```json
{
  "shapes": [
    { "type": "box", "confidence": 0.81, "match": 0.99, "saturation": 0.01, "contrast": 10.13,
      "x": 400, "y": 278, "w": 29, "h": 27, "area": 723,
      "center_x": 412.0, "center_y": 291.0 },
    { "type": "circle", "confidence": 0.55, "match": 0.94, "saturation": 0.00, "contrast": 17.20,
      "x": 510, "y": 284, "w": 23, "h": 19, "area": 332,
      "center_x": 520.0, "center_y": 293.0 },
    { "type": "triangle", "confidence": 0.77, "match": 0.95, "saturation": 0.00, "contrast": 6.25,
      "x": 264, "y": 280, "w": 19, "h": 20, "area": 220,
      "center_x": 273.0, "center_y": 289.0 }
  ],
  "detected": ["box", "circle", "triangle"],
  "exposure": { "initial": {"aec": 208, "contrast": -2, "ir": 255},
                "final": {"aec": 408, "contrast": -2, "ir": 170},
                "attempts": 2, "adjusted": true, "score": 3.77 },
  "threshold": 38,
  "contrast": 0.575,
  "image": "data:image/jpeg;base64,..."
}
```

- `shapes[].type` — `box`, `circle` or `triangle`.
- `shapes[].confidence` — 0..1, how far ahead the winning template was.
- `shapes[].match` — 0..1, how well the blob fitted the shape it was called.
- `shapes[].saturation` — 0..1, how much of the blob is as bright as the blob's own
  brightest pixel.
- `shapes[].contrast` — how much brighter the blob is than the band of pixels touching
  its outline (about 2.4–3.1 at night, about 1.5 in daylight with a black border).
- `shapes[].x/y/w/h` — bounding box in the frame's pixel coordinates, `area` — blob size.
- `shapes[].center_x/center_y` — the middle of the blob, which is what to map back to a bin.
- `detected` — the shapes the service is **sure** about, as a plain list of names:
  everything with a confidence over 0.5, with no scores on it. A small disc is a blurry
  disc, so it comes out with a lower confidence than the square and the triangle, and it
  can drop out of this list while still being in `shapes`.
- `threshold` — the brightness the frame was read at, 0..255.
- `contrast` — 0..1, how cleanly that threshold splits the frame.
- `image` — **the frame that was used**, as a base64 JPEG, with **the detected shapes
  drawn on it**: the outline of each reported shape in a colour of its own (green box,
  blue circle, orange triangle), three pixels thick. When `crop` is set, this is only
  the cropped region; when `contrast_boost`/`sharpen` are set, it is the boosted/
  sharpened copy that was searched. This is the picture the shapes were read from, so a
  caller can see what the service saw. Anything bright in it that is not outlined was
  not a shape.
- `exposure` — what the hunt did: the camera's settings before and after, how many rounds
  it took and the score of the frame it kept.

The service reports **every** shape it finds; mapping a shape back to a bin is the
caller's job (use `center_x`/`center_y`).

### How a shape is classified

1. **Top hat** — the frame is flattened to a luminance plane
   (`0.299R + 0.587G + 0.114B`) and the *top hat* of it is taken: the plane minus its
   opening, which leaves only what is **brighter than its surroundings**. The room, the
   sunlit wall and the shadows all vanish; the reflective tape, being a reflector, does
   not. The window is 41 pixels across (`topHatRadius`), so it has to be wider than the
   markers — at 30 pixels they survive whole, and a larger structure does not.
2. **Threshold** — the top hat is split with **Otsu's method**: the threshold that best
   separates the pixels into two classes. The same split is scored as `contrast` (0..1) —
   how cleanly the tape stands out from the background. The contrast filter itself is
   measured on the original luminance plane, not the top hat: a blob has to be brighter
   than the band of pixels touching its outline.
3. **Read it again, lower** — Otsu splits the frame into the *big* bright things and the
   rest, so a marker that catches the light only weakly falls on the wrong side of the
   split and is lost. The frame is therefore read again at a few lower thresholds, and
   the reading that shows the most tape wins; the threshold that won is the one reported.
   The junk that comes with the lower thresholds is thrown out by the match and contrast
   filters.
4. **Components** — pixels above the threshold are grouped into 8-connected blobs; blobs
   smaller than `min_area` are dropped. A blob wider or taller than the top hat window
   (41 pixels, plus slack for a marker turned on its bin) is a lit surface, not tape,
   and is dropped.
5. **Classify** — for each blob, the classifier sweeps the viewing angle in 5° steps and
   slices the blob, measuring the chord length of every slice. That silhouette is
   compared against three ideal outlines — a box (constant chord), a circle
   (semi-ellipse) and a triangle (a straight ramp, either way up). Three more measures
   break the ties, each against a **band** rather than an exact value, because a soft
   edged or clipped shape does not measure exactly what a clean one does:
   - **fill** — the share of its own frame the blob covers. Box 0.85–1, disc 0.70–0.85,
     triangle 0.43–0.75. A blob cannot cover more than its own frame, so a fill reading
     a few percent over 1 on a small blob is pixel quantisation, and is clamped to 1
     rather than scored as a poor box.
   - **plateau** — the share of the slices sitting at nearly full width. Box 0.7–1, disc
     0.30–0.55, triangle 0–0.30.
   - **variation** — how much the distance from the blob's centre to its outline changes
     with the angle. A disc is round (0–0.08), a square has four lobes (0.08–0.17), a
     triangle three (0.17–0.5).

   The best angle wins per template, and the best template wins overall; `confidence`
   is the gap to the runner-up.

   The outer slices are left out of the comparison, because a soft edged shape tapers
   there and every template does not. The ideal outline is still measured over the
   whole silhouette though, so a disc is measured against the arc it really is and not
   against a half ellipse that has been cut short.

### Camera exposure

The camera is given by its snapshot URL and the service works out how to drive it. If
the camera is an **ESPHome device** — an ESP32 camera running ESPHome serves its
snapshot on port 8081 and its entities on the web server on port 80 — the service asks
that web server what it can do and hunts through it on its own:

| Channel | What it is | Range |
|---|---|---|
| `aec` | the exposure time | 60–1200, in steps of 200 |
| `ir` | the brightness of the IR light | 0–255, in steps of 85 |
| `contrast` | the camera's own contrast | −2–2, in steps of 1 |

The IR light is turned on for the hunt (the tape only shines when it is lit by IR) and
the camera is put back the way it was found afterwards. Every automatic mode is switched
off while measuring exposure scores, so the camera is not still adjusting between frames:
`aec_mode` to Manual and `agc_mode` (automatic gain) to Manual, alongside the hunt's own
holding of exposure time, IR brightness and contrast. Afterwards the exposure time and
contrast are restored to the values they had, `aec_mode` is put back on automatic (and
`agc_mode` to what it was), and the IR light is back off if it was off. Any numeric value
is written back before the automatic mode is re-enabled. The hunt takes
`1 + 2 × channels × tries` snapshots — 13 with the settings above — plus `settle_ms` of
settling after prepare, after each change, and before the first frame.

The frames are scored by **how much tape comes out of them**: the confidence of the
shapes the caller expects, plus how much brighter the best shape-like thing in the
frame is than the ring around it. The score is deliberately not how bright the frame
is: a brighter frame separates well but lifts the background with it, and the tape ends
up no clearer than before.

A camera that is not an ESPHome device is used as it is: one frame, no hunt. A caller
who wants to drive such a camera themselves — or who wants Home Assistant with a token
in the headers — supplies the `exposure` spec instead, and the service follows it. The
spec is supplied by the caller so the camera can be anything: a plain REST API, a
custom service, or Home Assistant with a token.

```json
"exposure": {
  "prepare": [ { "url": "http://camera/select/aec_mode/set", "method": "POST",
                 "query": { "option": "Manual" } } ],
  "restore": [ { "url": "http://camera/select/aec_mode/set", "method": "POST",
                 "query": { "option": "Auto" } } ],
  "channels": [
    { "name": "aec",
      "get": { "url": "http://camera/number/aec" },
      "set": { "url": "http://camera/number/aec/set", "method": "POST",
               "query": { "value": "{{value}}" } },
      "value_key": "value", "min": 60, "max": 1200, "step": 200 },
    { "name": "ir",
      "get": { "url": "http://camera/light/ir_led" },
      "set": { "url": "http://camera/light/ir_led/turn_on", "method": "POST",
               "query": { "brightness": "{{value}}" } },
      "value_key": "brightness", "min": 0, "max": 255, "step": 85 }
  ],
  "settle_ms": 400, "tries": 1
}
```

- `channels` — the values the service can move, in the order it tries them. Each has:
  - `name` — what to call it in the response.
  - `get` — where to read the current value from. `value_key` is the dotted path to it
    in the JSON reply (`"value"`, `"attributes.exposure"`, or Home Assistant's `"state"`,
    which is *text*). A reply that is a list rather than an object is accepted.
  - `set` — where to write an absolute value. `"{{value}}"` is replaced with the number,
    in the body or in a query parameter (`query`).
  - `up` / `down` — optional relative calls for cameras that only take a direction
    (`{"command": "exposure_up"}`). Used when `set` is absent.
  - `min`, `max`, `step` — the range to move within and how far to step.
- `prepare` — calls made once before the hunt, e.g. to switch the camera out of automatic
  exposure so the value that gets set is the one it uses. On an ESPHome camera the service
  appends `aec_mode=Manual` and `agc_mode=Manual` itself; anything you list here runs
  before those.
- `restore` — calls made once after the hunt, to put the camera back the way it was.
- `settle_ms` — how long to wait after prepare, after a change, and before the first
  snapshot. The camera restarts its sensor when its settings change, so a frame taken
  too early is worthless. Default 800 (the ESPHome auto-discovered camera uses 800;
  caller-supplied specs use this value).
- `tries` — how many rounds over the channels to try. Default 1.

The hunt tries each channel one step up and one step down from where it is, keeps the
frame that scores best, and puts the camera back where that frame was taken. It costs
`1 + 2 * channels * tries` snapshots.

**What a frame is scored on** matters more than it looks: it is how much tape comes out
of the frame, not how bright the frame is. A brighter frame separates well but lifts
the background with it, and the tape ends up no clearer than before. With `expect` set
the score is the summed confidence of the expected shapes the frame actually reports
(after the `min_match`/`min_saturation`/`min_contrast` filters) plus how much the
brightest shape-like thing in the frame stands out from its surroundings; without
`expect`, only the second part counts. When `crop` is set, scoring is measured inside
that rectangle only, so bright objects outside it cannot win the hunt.

### This camera (ESPHome on an ESP32-S3)

The camera is an ESPHome device. `esp32_camera_web_server` serves the snapshot on
**port 8081** (`http://seeed-bincam:8081/`) and the stream on 8080. That component has
**no camera control endpoint** — only `/` — but the ordinary ESPHome `web_server` is
also running on **port 80** and exposes the entities, which is where the control lives:

- **Exposure time** — read `GET /number/aec` (the reply has `"value":"208"`, as *text*),
  write `POST /number/aec/set?value=600`. The camera only uses the value when
  `aec_mode` is `Manual`, so switch it first with
  `POST /select/aec_mode/set?option=Manual` — that is what the `prepare` call is for.
- **IR LED** — read `GET /light/ir_led` (`"brightness":255`), write
  `POST /light/ir_led/turn_on?brightness=200`. This is the more effective lever at
  night: a longer exposure brightens the frame but also washes the tape out, while more
  IR light only brightens the tape.
- **Gain and contrast** — `number/agc` and `number/contrast` are there too, if the
  camera's `agc_mode` is left on `Manual`.
- **Home Assistant** works the same way through its REST API, if the camera is behind it
  rather than on the network.

Three quirks of the camera, all found by testing against it:

- **A POST needs a `Content-Length`.** A POST with no body at all is refused with
  "Client must specify Content-Length".
- **A successful POST answers with an empty body**, not JSON.
- **It drops connections when it is busy.** A burst of requests right after it has been
  taking frames gets the connection reset; the service retries once and waits a moment
  before the next frame, because the camera restarts its sensor when its settings change.

The camera's `ae_level: 2` and `horizontal_mirror: True` in its config mean the frame is
mirrored and the sensor's own exposure level is already turned up.

**The IR light does not light the scene.** The entity flips to `ON` and the frame does
not change: at a long exposure the frame with the IR on and the frame with it off have
the same mean brightness, and the difference between the two frames is smaller than the
difference between two frames taken one second apart with the same settings. The camera
has no IR-cut filter and its lens passes IR, so the light should reach the tape — so
either the `light.ir_led` output is not wired to the illuminator, or the illuminator
needs a separate enable. Until that is sorted out, the tape only shines at night, when
the IR is the only light there is.

## Working in this repo

```bash
go build ./...          # build
go vet ./...            # vet
go test ./...           # unit tests
go run ./cmd/main.go -port 8080
curl -X POST localhost:8080/detect -d @payload-shapes.json
LOG_LEVEL=debug go run ./cmd/main.go -port 8080   # with the debug logs
```

There are unit tests in `service/` (`detect_test.go`, `esphome_test.go`,
`exposure_test.go`) and no lint config. A behavioural change here should come with at
least one focused test — the image maths is easy to break silently.

Debugging a false positive/negative? The service logs every blob it classifies at
`LOG_LEVEL=debug`, with the scores that decided it: the shape it was called, its
confidence, match, saturation and contrast, where it is in the frame, and which filter
dropped it. The `image` field of the response is the frame the shapes were read from,
with the reported shapes outlined on it, so what the service saw can be looked at
directly.

## Known constraints (do not build on these)

- **No request timeout and no cancellation.** The HTTP client has a 10 second timeout per
  call, but the exposure hunt makes many of them, so a request against a slow camera
  runs for as long as the hunt takes.
- **The URL is an SSRF vector.** It is fetched server-side with TLS verification disabled
  and no allowlist, so it can reach internal hosts and cloud metadata endpoints.
- **The download response status code is never checked** — only the byte count and whether
  it decodes as an image.
- **The hunt moves the camera.** It changes the exposure time, the IR light and the
  contrast, and puts them back afterwards. The camera is shared: nothing else should be
  using it while a request is in flight, and the hunt takes 13 snapshots.
- **The exposure hunt is not repeatable.** The camera's frames differ from one to the
  next, so two hunts can end on different frames and report different shapes. The tape
  is in the frame either way; the confidence of a small disc is what moves.
- **The threshold is an absolute brightness**, so it has to be retuned whenever the
  resolution, the camera angle or the exposure changes. It is not scale-invariant.

### Shape detection (`/detect`)

- **Only three shapes are known** — box, circle, triangle — and the tape is assumed to be
  a **filled** shape. An outline-only sticker is not recognised.
- **The markers have to be smaller than the top hat window** (41 pixels). If the camera
  moves closer and the tape grows past that, it vanishes from the top hat and nothing is
  reported at all — raise `topHatRadius` if that happens.
- **The filters drop the junk by default.** `min_match` and `min_contrast` throw away
  the lit ceiling band and the reflections that are not tape, so a night frame comes back
  with just the markers. Lower them to see every blob.
- **A square rotated ~45° is genuinely ambiguous** with a triangle: seen along one
  direction their silhouettes are identical. The fill prior breaks the tie, but expect a
  low confidence there.
- **Occlusion and shapes cut off by the frame edge** change the fill ratio and can flip
  the classification. That is what `min_area` and the confidence value are for.
- **A small disc is a blurry disc.** Its confidence sits near the 0.5 that `detected`
  needs, so it can be in `shapes` and out of `detected` from one request to the next.
- **Daylight is a different problem, and it is not an exposure problem.** The camera's
  automatic exposure drives a sunlit scene into the ISP's highlight compression: the tape
  (254), the sunlit bin face (221) and the band of sunlight on the wall (250) all land on
  top of each other, and the tape's silhouette is gone. Shortening the exposure helps
  that part, but the tape is then no brighter than the face it is stuck to. Without a
  border a daylight frame reports **no shapes** rather than a wrong one; a wrong answer
  is worse than no answer. What separates the tape in daylight is the small black border
  printed around it: the bright blob is framed by a dark band, the contrast measurement
  follows the blob's outline, and `min_contrast` is 1.45 rather than 2.0, so a bordered
  marker on a sunlit bin face is reported. A borderless marker on a sunlit panel still
  is not. If you cannot add a border, you can gate checks on the light level yourself:
  the camera's `sensor.brightness` ADC reads about 3% at night and 90% in daylight.
- **The exposure hunt costs camera snapshots** — `1 + 2 * channels * tries` of them,
  plus the settle time after every change. It keeps the frame with the best score, and
  leaves the camera on the settings that produced it.
- **The camera is shared and slow.** It drops connections under a burst and restarts its
  sensor whenever its settings change, so the first frame after a change is worthless.
  The service retries a dropped connection once and waits before each frame; if the
  camera is being used by something else at the same time, expect failures.
- **The exposure spec carries the caller's credentials** (Home Assistant tokens and the
  like) in its headers. `/detect` logs only the URL, never the spec — keep it that way.
- **The automatic threshold follows the frame's brightness.** Re-encode the frame, or change
  its exposure, and the threshold moves with it — enough to merge neighbouring blobs into
  one. `min_area` and the confidence value are the guard rails against that.
- **Tape that is stuck to something dimmer merges with it.** A bright patch touching a
  bright surface is one blob, not two. That is what `fixtures/bins_night_square_only.jpg`
  shows: the tape on its own is a clean square, but a lower threshold pulls in the label
  below it.
- **`/detect` writes nothing to the working directory.**
