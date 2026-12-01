# AGENTS.md

## What this program is

A Go HTTP service for a **smart bin rack**. A camera watches bins standing in fixed,
known positions. Each bin carries a strip of **IR-reflective tape**; the camera emits IR
light, the tape returns it to the lens, so a bin that is *present* shows up as a bright
rectangle inside its known zone.

The service turns "is that bin in its slot?" into a boolean per zone.

- Bin positions are fixed and known → the caller sends one **zone** (a rectangle in image
  coordinates) per expected bin.
- The request carries a **URL of a camera snapshot** → the service downloads it.
- The snapshot is adjusted so IR-lit tape reads as pure white and everything else as black.
- Each zone becomes a rectangle in the processed image; a rectangle that lights up is a
  bin that is present.
- The request carries a **threshold** per zone: the number of white pixels that must
  appear inside the zone for it to count as present.
- The response says which zones are present and which are not.

```
camera snapshot (URL)  ──▶ download ──▶ grayscale + sigmoid ──▶ per-zone mask ──▶ count white px
                                                                                        │
                     { "detections": {"red": true, "yellow": false, ...} } ◀── threshold compare
```

## Layout

| Path | Role |
|---|---|
| `cmd/main.go` | Entry point. `-port` flag (default `8080`), sets zerolog global level to Debug, calls `server.StartServer`. |
| `server/server.go` | HTTP layer. `POST /analyze` → JSON, `POST /masked` → JPEG, `POST /detect` → JSON. Decodes the request, maps zones to `service.IAZone`, calls the service. |
| `service/service.go` | Zone-based image work. `ImageService` implements the `ImageAnalyzer` interface: `Download`, `Adjust`, `Mask`, `Analyze`, `SaveAs`, `WriteTo`, `Base64`. |
| `service/detect.go` | Shape-based detection (new). Otsu thresholding, connected components, and the box/circle/triangle classifier behind `POST /detect`. |
| `service/exposure.go` | Camera exposure control (new). The caller-supplied exposure spec, the HTTP driver behind it, and the hunt for the frame with the best contrast. |
| `payload.json` | Example `/analyze` request body (points at `http://seeed-bincam:8081/`, three zones: red/yellow/green). |
| `payload-shapes.json` | Example `/detect` request body, driving the exposure through the camera's own API. |
| `payloads/` | More request bodies to post, with a `README.md` and a `post.sh` that runs them all against a running server. |
| `fixtures/` | Real frames from the camera: `bins_night_square_only.jpg` (one square of tape), `bins_night_all_shapes.jpg` (a square, a triangle and a disc), and the daylight pair `bins_day_autexposure.jpg` (the camera's own exposure, where the sun has washed the tape out) and `bins_day_short_exposure.jpg` (the same scene at AEC 80, where the tape separates from the sunlit bin face by 130 levels). The tests use them and skip if they are missing. |
| `Dockerfile` | Multi-stage Alpine build → single static binary, `EXPOSE 8080`. |
| `.github/workflows/docker-publish.yml` | On push to `main`, builds and pushes the `linux/arm64` image to GHCR. |
| `.github/agents/go-code-review.agent.md` | A code-review agent definition. Keep it in sync when the service's shape changes. |
| `manifest.yaml` | Kubernetes Service: port 80 → targetPort 8080. |
| `ollama.yaml` | Kubernetes Ingress for *open-webui*. Unrelated to this service — ignore it. |
| `original.jpeg`, `adjusted.jpeg`, `masked.jpeg` | Debug dumps written to the working directory by every request (both endpoints run the full pipeline). Untracked. |

## HTTP API

Request body (both endpoints):

```json
{
  "url": "http://seeed-bincam:8081/",
  "image": "data:image/jpeg;base64,...",
  "zones": [
    { "name": "red", "threshold": 150, "coords": [297, 271, 354, 302] }
  ]
}
```

- `url` — camera snapshot URL, fetched with `GET`.
- `image` — the frame inline, base64. Raw base64 or a `data:image/jpeg;base64,...` data
  URL both work; the value the service returns in its own `image` field can be fed
  straight back in. **When `image` is set, `url` is not fetched at all** — and on
  `/detect` there is no exposure to hunt for, because there is no camera to re-shoot.
- `zones[].name` — the key in the response map (e.g. `"red"`).
- `zones[].coords` — `[x1, y1, x2, y2]` in **pixel coordinates of the downloaded image**,
  top-left origin. The zone must line up with where that bin's tape appears.
- `zones[].threshold` — **absolute count of white pixels** inside the zone (not a ratio,
  not a percentage). `150` means "150 white pixels or more".

`POST /analyze` response:

```json
{
  "detections": { "red": true, "yellow": false },
  "image": "data:image/jpeg;base64,..."
}
```

`image` is the base64 data URL of the **masked** image — the same picture `POST /masked`
returns as raw JPEG. It is there so a caller can eyeball what the service saw.

## Shape detection — `POST /detect`

The zone-based endpoint above asks *is there something in this rectangle*. `/detect` asks
*what shape is the reflective tape in this frame* — no zones, so no misalignment to tune.

Request body:

```json
{
  "url": "http://seeed-bincam:8081/",
  "min_area": 150,
  "exposure": { "...": "see below" }
}
```

- `url` — camera snapshot URL.
- `image` — the frame inline, base64. Raw base64 or a `data:image/jpeg;base64,...` data
  URL both work; the value the service returns in its own `image` field can be fed
  straight back in. **When `image` is set, `url` is not fetched at all** — and on
  `/detect` there is no exposure to hunt for, because there is no camera to re-shoot.
- `min_area` — smallest blob to report, in pixels. Default 150.
- `level` — optional fixed brightness threshold (0..1). Omit it for the automatic one.
- `max_shapes` — most shapes to report. Default 20.
- `min_match` — how well a blob has to fit the shape it was called to be reported.
  Default 0.5. A blob that fits nothing well is not a shape.
- `min_saturation` — how much of a blob has to be as bright as the brightest thing in
  the frame to be reported. Default 0.2. At night the tape blows the sensor out and the
  room does not, so this is what separates them; in daylight the tape is *not* the
  brightest thing in the room, so this filter turns the whole frame into "no shapes",
  which is the safe answer.
- `min_contrast` — how much brighter a blob has to be than the ring of pixels around it
  to be reported. Default 2.0. The tape is a reflector, so it stands out from whatever it
  is stuck to, day or night (about 3× at night).
- `expect` — the shapes the caller expects, e.g. `["box", "circle", "triangle"]`. This is
  what the exposure hunt optimises for, so set it when you know what the bins carry.
- `exposure` — optional. See "Camera exposure" below.

Response body:

```json
{
  "shapes": [
    { "type": "circle", "confidence": 0.33, "match": 0.85, "saturation": 0.76,
      "x": 454, "y": 338, "w": 20, "h": 18, "area": 305,
      "center_x": 463.0, "center_y": 346.5 }
  ],
  "detected": [
    { "type": "box", "confidence": 0.59, "x": 402, "y": 280, "w": 31, "h": 27 },
    { "type": "triangle", "confidence": 0.81, "x": 356, "y": 336, "w": 20, "h": 17 }
  ],
  "exposure": { "initial": {"aec": 208, "ir": 255}, "final": {"aec": 408, "ir": 255},
                 "attempts": 1, "adjusted": true, "score": 1.97 },
  "threshold": 178,
  "contrast": 0.71,
  "image": "data:image/jpeg;base64,..."
}
```

- `shapes[].type` — `box`, `circle` or `triangle`.
- `shapes[].confidence` — 0..1, how far ahead the winning template was.
- `shapes[].match` — 0..1, how well the blob fitted the shape it was called.
- `shapes[].saturation` — 0..1, how much of the blob is as bright as the brightest thing
  in the frame.
- `shapes[].contrast` — how much brighter the blob is than the ring of pixels around it
  (about 3 for the tape at night).
- `shapes[].x/y/w/h` — bounding box in the frame's pixel coordinates, `area` — blob size.
- `detected` — the shapes the service is **sure** about, as a plain list: everything with
  a confidence over 0.5, with no scores on it. The disc in the example above is missing
  from it because a 19 pixel disc is a blurry disc and the classifier is not certain of
  it; the other two are in.
- `image` — the thresholded frame with **the detected shapes drawn on it**: the outline
  of each reported shape in a colour of its own (green box, blue circle, orange
  triangle), three pixels thick. Anything left white and unoutlined was not a shape.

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
   how cleanly the tape stands out from the background.
3. **Components** — pixels above the threshold are grouped into 8-connected blobs; blobs
   smaller than `min_area` are dropped.
4. **Classify** — for each blob, the classifier sweeps the viewing angle in 5° steps and
   slices the blob, measuring the chord length of every slice. That silhouette is
   compared against three ideal outlines — a box (constant chord), a circle
   (semi-ellipse) and a triangle (a straight ramp, either way up). Three more measures
   break the ties, each against a **band** rather than an exact value, because a soft
   edged or clipped shape does not measure exactly what a clean one does:
   - **fill** — the share of its own frame the blob covers. Box 0.85–1, disc 0.70–0.85,
     triangle 0.43–0.75.
   - **plateau** — the share of the slices sitting at nearly full width. Box 0.7–1, disc
     0.30–0.55, triangle 0–0.30.
   - **variation** — how much the distance from the blob's centre to its outline changes
     with the angle. A disc is round (0–0.08), a square has four lobes (0.08–0.17), a
     triangle three (0.17–0.5).

   The best angle wins per template, and the best template wins overall; `confidence`
   is the gap to the runner-up.

### Camera exposure

`exposure` is optional. Without it the service takes one frame and works with it. With
it, the service moves the camera's settings around — its exposure time, the brightness of
its IR light — and keeps the frame that scores best. That is how it copes with daylight
and night, where the right settings are completely different.

The spec is supplied by the caller so the camera can be anything: a plain REST API, a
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
  exposure so the value that gets set is the one it uses.
- `restore` — calls made once after the hunt, to put the camera back the way it was.
- `settle_ms` — how long to wait after a change before the next snapshot. The camera
  restarts its sensor when its settings change, so a frame taken too early is worthless.
  Default 500.
- `tries` — how many rounds over the channels to try. Default 1.

The hunt tries each channel one step up and one step down from where it is, keeps the
frame that scores best, and puts the camera back where that frame was taken. It costs
`1 + 2 * channels * tries` snapshots.

**What a frame is scored on** matters more than it looks. With no `expect` in the request
the score is how cleanly the frame splits into two, which is a poor guide: a brighter
frame separates well but lifts the background with it, and the tape ends up no clearer
than before. With `expect` set, the score is the summed confidence of the expected
shapes — the frame where the tape comes out best is the one that is kept.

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

## The pipeline (`service/service.go`)

`Analyze()` runs the stages in order and drops a debug JPEG of each stage in the working
directory.

1. **Download** (`Download`) — `GET` the URL with `InsecureSkipVerify` TLS (the camera uses
   a self-signed cert). Rejects bodies under 100 bytes, decodes the image. Fails if the
   body is not a decodable image, so an HTML error page from the camera shows up as
   "failed to decode image".
2. **Adjust** (`Adjust`) — the IR trick. Grayscale, then find the **max brightness** in
   the frame and set the midpoint at `max/2 * 1.1`, applying `AdjustSigmoid(midpoint, 40)`.
   Sigmoid pushes everything above the midpoint toward white and everything below toward
   black, so the IR-lit tape saturates to white and the unlit background drops out.
3. **Mask** (`Mask`) — builds a new all-black image the size of the snapshot. For each
   zone it crops the adjusted image to the zone rectangle, takes the ~70th percentile of
   that crop's pixel brightness (see `Median` below), floors the midpoint at `0.3`, and
   applies `AdjustSigmoid(midpoint, 100)` to the crop. The lit strip inside the zone goes
   white, the rest of the zone goes dark. The crop is pasted onto the black canvas at the
   zone's original position — so the final image is a black frame with one bright
   rectangle per zone.
4. **Analyze** (in `Analyze`) — for each zone, crop the **masked** image to the zone
   rectangle, count pixels whose mean brightness is `> 0.5`, and compare that count with
   `zone.threshold`. `count > threshold` → present (`true`), otherwise `false`.

Note the code comment in `Mask` mentioning "standard luminance formula 0.299R + 0.587G +
0.114B" is wrong — the code uses a plain mean of R, G and B. Same in `Analyze`.

`Median[T]` in `service.go` is **not a median**: it sorts and returns the element at index
`int(len*0.7)`, i.e. the ~70th percentile. The name is misleading; the intent is "only the
brightest ~30% of the zone becomes white", which is what isolates the tape strip.

## Working in this repo

```bash
go build ./...          # build
go vet ./...            # vet (one known warning: WriteTo signature, see below)
go test ./...           # unit tests
go run ./cmd/main.go -port 8080
curl -X POST localhost:8080/analyze -d @payload.json
curl -X POST localhost:8080/detect  -d @payload-shapes.json
```

There are unit tests in `service/` (`detect_test.go`, `exposure_test.go`) and no lint
config. A behavioural change here should come with at least one focused test — the image
maths is easy to break silently.

Debugging a false positive/negative? Look at the three JPEGs left in the working directory:
`original.jpeg` (what the camera saw), `adjusted.jpeg` (after the IR contrast step),
`masked.jpeg` (the black frame with one bright rectangle per zone). If the bright
rectangle is not inside the requested zone, the coordinates are wrong — in the committed
sample the `red` zone's tape sits a few pixels below the zone's bottom edge, so some lit
pixels are clipped. If the rectangle is there but dim, the `Adjust` midpoint or the `Mask`
percentile needs tuning.

Size the threshold against the **lit tape area, not the zone area**: the tape strip is
narrower than the zone rectangle, so a zone can be mostly black and still be "present".

## Known constraints (do not build on these)

- **`Analyze()` panics on error** instead of returning it. `Download`/`Adjust`/`Mask`
  failures panic inside the handler, so net/http recovers it and the client gets a dropped
  connection instead of a `500`. The 500 path in `server.go` is effectively unreachable for
  those failures.
- **No request timeout and no cancellation.** The `ctx` passed to `NewImageService` is
  dropped on the floor (never stored), the HTTP client has no timeout, and the response
  body size is unbounded — a hanging or hostile camera URL hangs the request forever.
- **The URL is an SSRF vector.** It is fetched server-side with TLS verification disabled
  and no allowlist, so it can reach internal hosts and cloud metadata endpoints.
- **`SaveAs` writes `original.jpeg` / `adjusted.jpeg` / `masked.jpeg` into the process
  working directory on every request.** Concurrent requests clobber each other's files and
  nothing ever cleans them up.
- **The download response status code is never checked** — only the byte count and whether
  it decodes as an image.
- **Coordinates are not validated** against the image bounds; out-of-range values produce
  empty crops and a `false` detection rather than an error.
- **`WriteTo(io.Writer) error`** conflicts with the `io.WriterTo` convention
  (`WriteTo(w) (int64, error)`), which is what `go vet` reports.
- **The threshold is an absolute pixel count**, so it has to be retuned whenever the
  resolution, camera angle, zone size or exposure changes. It is not scale-invariant.

### Shape detection (`/detect`)

- **Only three shapes are known** — box, circle, triangle — and the tape is assumed to be
  a **filled** shape. An outline-only sticker is not recognised.
- **The filters are tuned for night.** `min_saturation` compares a blob against the
  brightest pixel in the frame, so it survives a change of exposure, but in daylight the
  tape is not the brightest thing in the room and may be dropped. Lower `min_saturation`
  if the daylight frames go missing.
- **Daylight is a different problem, and it is not an exposure problem.** The camera's
  automatic exposure drives a sunlit scene into the ISP's highlight compression: the tape
  (254), the sunlit bin face (221) and the band of sunlight on the wall (250) all land on
  top of each other, and the tape's silhouette is gone. Shortening the exposure fixes
  that part — at AEC 80–160 the clipping drops from 13% of the frame to under 1% and the
  tape separates from its surroundings by 130–150 levels instead of 58 — and the exposure
  hunt now finds that on its own, by scoring a frame with no shapes in it by how much its
  brightest small thing stands out. But the tape then merges with the sunlit bin face, so
  the frames still report **no shapes** in daylight. That is deliberate: `min_saturation`
  rejects them, because the tape is not the brightest thing in a sunlit room, and a
  wrong answer is worse than no answer. Until there is a detector that can read a
  16-level bump against a sunlit panel, gate the checks on the light level: the camera's
  `sensor.brightness` ADC reads about 3% at night and 90% in daylight.
- **The markers have to be smaller than the top hat window** (41 pixels). If the camera
  moves closer and the tape grows past that, it vanishes from the top hat and nothing is
  reported at all — raise `topHatRadius` if that happens.
- **The filters drop the junk by default.** `min_match` and `min_saturation` throw away
  the lit ceiling band and the reflections that are not tape, so a night frame comes back
  with just the markers. Lower them (or set `min_saturation` to 0) to see every blob.
- **A square rotated ~45° is genuinely ambiguous** with a triangle: seen along one
  direction their silhouettes are identical. The fill prior breaks the tie, but expect a
  low confidence there.
- **Occlusion and shapes cut off by the frame edge** change the fill ratio and can flip
  the classification. That is what `min_area` and the confidence value are for.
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
- **Tape that is stuck to something dimmer merges with it.** The threshold floor keeps
  dim surroundings out, but a bright patch touching a bright surface is one blob, not
  two. That is what `fixtures/bins_night_square_only.jpg` shows: the tape on its own is
  a clean square, but a lower threshold pulls in the label below it.
- **`/detect` writes nothing to the working directory**, unlike `/analyze`, which still
  dumps its three debug JPEGs.
