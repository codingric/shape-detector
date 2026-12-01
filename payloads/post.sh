#!/bin/sh
# Posts the sample payloads to a running shape-detector and prints what came back.
#
#   ./post.sh                      # against http://localhost:8080
#   ./post.sh http://host:8080     # against somewhere else
#
# It only posts the payloads that do not touch the camera, so it is safe to run
# against a camera someone else is using. The camera ones are detect-simple.json,
# detect-expect.json, detect-esphome.json and detect-homeassistant.json.

set -e
SERVER=${1:-http://localhost:8080}
DIR=$(dirname "$0")

post() {
  endpoint=$1
  file=$2
  printf '\n=== %s (%s) ===\n' "$file" "$endpoint"
  curl -sS -X POST "$SERVER/$endpoint" -d @"$DIR/$file" \
    | python3 -c '
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    print("  (no JSON back)")
    raise SystemExit
if "shapes" in d:
    e = d.get("exposure") or {}
    print("  threshold=%s contrast=%s" % (d.get("threshold"), round(d.get("contrast", 0), 3)))
    if e.get("initial"):
        print("  exposure: %s -> %s  score=%s" % (e.get("initial"), e.get("final"), round(e.get("score", 0), 2)))
    for s in d["shapes"]:
        print("  %-9s conf=%.2f  at (%d,%d) %dx%d  area=%d" % (
            s["type"], s["confidence"], s["x"], s["y"], s["w"], s["h"], s["area"]))
    if d.get("detected"):
        print("  detected (confidence over 0.5):")
        for s in d["detected"]:
            print("    %-9s conf=%.2f  at (%d,%d) %dx%d" % (
                s["type"], s["confidence"], s["x"], s["y"], s["w"], s["h"]))
elif "detections" in d:
    for name, found in sorted(d["detections"].items()):
        print("  %-8s %s" % (name, "present" if found else "absent"))
else:
    print("  %s" % json.dumps(d)[:300])
'
}

post detect detect-all-shapes-inline.json
post detect detect-square-only-inline.json
post analyze analyze-inline-image.json
post analyze analyze-zones.json

printf '\nThe masked endpoint returns a JPEG:\n'
curl -sS -o /tmp/masked.jpg -w '  http=%{http_code} type=%{content_type} bytes=%{size_download}\n' \
  -X POST "$SERVER/masked" -d @"$DIR/masked-zones.json"

printf '\nCamera payloads (these move the camera around):\n'
for f in detect-simple.json detect-expect.json detect-esphome.json detect-homeassistant.json; do
  printf '  %s\n' "$DIR/$f"
done
