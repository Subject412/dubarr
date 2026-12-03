# Frontend assets sourced from gitignored fixtures

Use when artwork lands in `testfiles/` (or another gitignored fixture dir) and the
app must ship it: a logo, a favicon, an apple-touch icon.

## Derive, never move

Production assets belong in `frontend/public/`. Never commit the fixture source
and never point the app at the fixture path — a clean checkout has no `testfiles/`.
Generate the sized derivatives in the asset commit and delete the obsolete asset
(old `favicon.svg`) in that same commit.

## Convert an opaque logo with a corner flood fill

A global white→transparent conversion punches holes through the logo's own light
lettering and gloss highlights, which share the background colour. Trim first,
then remove only the background region connected to a corner:

```sh
magick SOURCE.png -trim +repage /tmp/logo-trim.png
magick /tmp/logo-trim.png -alpha set -fuzz 6% -fill none -draw "alpha 0,0 floodfill" /tmp/logo.png
magick /tmp/logo.png -resize 512x /tmp/icon-512.png
magick /tmp/logo.png -resize 192x /tmp/icon-192.png
magick /tmp/logo.png -resize 32x  /tmp/favicon-32.png
magick /tmp/logo.png -background none -gravity center -resize 180x180 -extent 180x180 /tmp/apple-touch-icon.png
```

Verify with `magick identify`: alpha present, tight crop, aspect preserved. A wide
mark must NEVER be stretched into a square favicon — pad with `-background none
-extent` instead. Update `frontend/index.html` link tags (icon, apple-touch,
theme-color) to match the emitted filenames.

`theme-color` must equal the app's actual dark surface token (`--color-surface`
in `frontend/src/index.css`), never a value copied from a spec or a guess — grep
the token. The meta colours mobile browser chrome, so a near match renders as a
visible seam. Check the finished logo on that EXACT surface colour: a white-derived
asset can hide a halo there. Enclosed transparent letter counters are correct;
white halos and knocked-out highlights are not.

## Placement and tests

A mark sitting beside the "Dubarr" wordmark is decorative: `alt=""` plus
`aria-hidden="true"`, `object-contain`, existing spacing scale. Why: otherwise a
screen reader announces the product name twice. Add a shell test asserting the
new `img` renders and the old mark is gone.

## Tracked build output

`backend/web/` is tracked: a UI change that is not rebuilt there ships a stale SPA
in the binary. Build after the source change and commit the regenerated directory
with it. For verification-only builds, have the tester restore tracked files and
delete untracked hashed assets, then assert `git status --porcelain` lists exactly
the slice's own files before calling the gate clean.

When Vite runs with `emptyOutDir:false`, superseded hashed assets survive the
rebuild. Delete unreferenced old assets (`git rm`) in the same commit and assert
that every filename in the rebuilt `backend/web/index.html` exists on disk —
replacing only the entry HTML ships dead files inside the binary.
