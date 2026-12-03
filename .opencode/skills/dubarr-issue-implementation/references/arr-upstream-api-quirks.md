# Upstream *arr API quirks

Use when a Sonarr/Radarr symptom is blamed on an API version, or when an upstream
field is expected to appear in dubarr's library. The companion Sonarr and Radarr
checkouts are authoritative for the contract; a correct-looking client call is not.

## Rules

1. Treat "wrong API version" as a hypothesis, not a diagnosis. Read the client's
   URL, HTTP verb and query parameters, then the upstream controller in the
   companion checkout: the controller attribute (`[V3ApiController]`,
   `[V5ApiController]`) and the method's verb attribute (`[HttpGet]`,
   `[HttpPost]`) settle the contract. Why: a version bump changes route prefixes
   and parameter names, but most symptoms come from a default the caller never
   set or a verb the handler does not expose.
2. A 405 pins a method mismatch, not a version mismatch. Check the exact verb
   attribute on the handler before changing the client version. Why: a GET-only
   handler returns the same 405 on every API version.
3. Check parameter DEFAULTS, not just parameter existence. Sonarr v3 episode
   listings omit the file unless `includeEpisodeFile=true`; Sonarr v5 replaced
   that switch with `includeSubresources` (values include `EpisodeFile`). Radarr
   embeds `movieFile` without a switch. Why: a syntactically valid response with
   zero file rows reads as "nothing matched" and poisons every downstream unit
   that assumes targets were found.
4. Pin the newest supported version per product (Sonarr v5, Radarr v3) and add
   runtime version fallback ONLY when the owner explicitly asks to keep old
   installs working. When told to drop old support, remove the old route and make
   the probe return a loud operator-readable version error instead of silently
   falling back. Assert that the old version fails loudly AND that the new
   sub-resource parameter is actually sent: a changed route prefix alone does not
   prove the call works. Why: a fallback keeps the retired contract alive in tests
   and turns a deliberate drop-support decision into an unfinished-looking change.
5. Verify where the upstream metadata actually lives before adding a UI column:
   audio languages arrive under `movieFile.mediaInfo.audioLanguages` /
   `episodeFile.mediaInfo.audioLanguages`, and a cache column may exist while the
   producer never writes it. Fix or verify the producer first. Why: a view that
   renders an unpopulated field ships a permanent empty column however correct
   the component is.
6. For dubarr's library, expose arr-reported audio languages; do not surface file
   size. Why: the operator cares about language detail, and an available size
   field is not a reason to add it.
7. Treat `arrmock` as route-aware, not contract-aware: only the episode-list route
   gates a sub-resource parameter; by-id and other list routes serve fixtures
   verbatim, so a dropped `includeSubresources` elsewhere passes unnoticed. Assert
   that the parameter was sent, not merely that the response contained a file.
   Why: a permissive fixture cannot disprove a missing query parameter.
