# Matroska donor track durations

## Where the value lives

- `ffprobe -v error -show_entries stream=index,codec_name,duration -of json donor.mkv`:
  `streams[].duration` is often **absent** for PCM audio inside MKV. Do not
  assume it exists.
- `mkvmerge -J donor.mkv`: per-track duration is in
  `properties.tag_duration` as `HH:MM:SS.nnnnnnnnn` (mkvmerge statistics tag),
  or `properties.duration` in nanoseconds when present.
  `properties.default_duration` is nanoseconds **per frame**, not the track
  duration; do not mistake it for one.
- The container duration (`ffprobe format.duration`) reflects the longest
  track; it is not the duration of every audio track.

## Probe commands

```bash
mkvmerge -J donor.mkv | python3 -c 'import json,sys; d=json.load(sys.stdin); [print(t["id"],t["type"],json.dumps(t.get("properties",{}))) for t in d["tracks"]]'
ffprobe -v error -show_entries stream=index,codec_name,duration -of json donor.mkv

# Version-independent fallback: extract the one track, then probe the file itself.
mkvextract tracks donor.mkv <track-id>:"$SCRATCH/donor-track.mka"
ffprobe -v error -show_entries format=duration -of json "$SCRATCH/donor-track.mka"
```

Use a fresh scratch directory per extraction when the prober caches results by
file stat; reused paths can return stale measurements.

## Parsing rules

- Accept a numeric JSON `duration` (nanoseconds) or numeric string; reject
  non-positive values.
- Parse `tag_duration` by splitting `HH:MM:SS.nnnnnnnnn` and converting the
  seconds component with float math, rounding to whole nanoseconds.
- Prefer ffprobe's per-stream duration, then mkvmerge's per-track value. Older
  mkvmerge builds may expose neither; in that case extract the track with
  `mkvextract` and probe the extracted file's format duration. Only report the
  duration as unknown if that measurement fails. Never substitute the container
  duration: it reflects the longest track, not the one under test.
