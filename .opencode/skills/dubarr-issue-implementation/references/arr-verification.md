# Verifying arr-facing work without arr credentials

The owner will not hand over Sonarr/Radarr API keys, and dubarr holds them encrypted anyway. Do not
ask for them; verify through dubarr's own authenticated endpoints:

- `POST /api/settings/arr/{kind}/test` → `{"kind":"sonarr","ok":true}` proves the client can talk
to the instance with the stored key. It uses whatever path the current build calls, so a passing
test after a version change is weak evidence on its own — pair it with a read that depends on the
new behaviour.
- `GET /api/library/series` exposes `episode_file_count`; `GET /api/library/movies` exposes
  `target_file_path`, `has_file`, `size_on_disk`, `video_codec`. Series at `0` while movies are
  populated means Sonarr returned no `episodeFile` — the sub-resource parameter was not asked for.
- `GET /api/library/series/{id}/seasons` exposes per-season `episode_file_count`; there is no
  `/episodes` route (it 404s).

Auth reality: live dubarr accepts `Authorization: Bearer <token>`; `X-Api-Key` is rejected even
though `AGENTS.md` claims otherwise. The arr containers are reachable only inside the docker network
(`sonarr:30027`, `radarr:30025`); those ports are not published on the NAS and Traefik returns 404
for guessed hostnames, so do not spend turns probing them.

Never echo a token, key or secret into a chat reply or a report; keep them in a 0600 env file under
`~/opencode-work/<release>/live.env` and source it.
