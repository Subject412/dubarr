# Container Image Publishing to GHCR and Docker Hub

Use when a release pipeline should push Docker images instead of (or alongside) archive assets. Keep this under the release-workflow umbrella: the tag model, version validation, and CI checks are the same.

## Settle these decisions before editing files

| Decision | What to fix explicitly |
|---|---|
| Trigger | Tag pushes matching `v*` only; no publish on branch pushes or PRs. |
| Image names | Confirm each namespace with the user before writing image references; the Docker Hub account may differ from the GitHub owner. Use the same image name in both, e.g. `ghcr.io/<owner>/<image>` and `<dockerhub-user>/<image>`. |
| Tag aliases | Derive one tag set (`X.Y.Z`, `X.Y`, `latest`) and feed it to both registries so they are identical. |
| Architectures | `linux/amd64,linux/arm64` via QEMU + Buildx in CI; local hosts may only sanity-check the native arch. |
| Visibility | Confirm both registries are publicly pullable after the push. A public GitHub repo makes GHCR images anonymous-pullable; do not force a GHCR Packages API flip. Docker Hub's first push creates the repo — verify its `is_private` flag and flip only when it is private. |
| Secrets | Docker Hub username + read/write/delete personal access token as repo secrets; `GITHUB_TOKEN` with `packages: write` for GHCR. |
| Runtime contents | If the app resolves helper binaries through `PATH`, bundle them in the final image and put their directory on `PATH`. |

## Workflow order

1. Validate the tag with a SemVer regex before any login or build; fail fast on `v` with no version.
2. `actions/checkout@v4`, `docker/setup-qemu-action`, `docker/setup-buildx-action`.
3. Log in to GHCR (`docker/login-action`, registry `ghcr.io`, user `${{ github.actor }}`, password `${{ secrets.GITHUB_TOKEN }}`) and Docker Hub (`secrets.DOCKERHUB_USERNAME` / `secrets.DOCKERHUB_TOKEN`).
4. Run `docker/metadata-action@v5` once with both image names in `images:` and semver tag types; use its `tags` output for the build step.
5. `docker/build-push-action@v6` with `platforms: linux/amd64,linux/arm64`, `push: true`, and `tags: ${{ steps.meta.outputs.tags }}`.
6. After the push, verify public access rather than blind-flipping. GHCR images in a public repository are already pullable without authentication — confirm with an anonymous `docker pull`/manifest inspect; do not call `PATCH /user/packages/container/<name>` from Actions (it can 404 even with `packages: write`). For Docker Hub, `GET /v2/repositories/<ns>/<repo>/` and check `is_private`; only if true, log in with the PAT and `PATCH` the same URL with `{"is_private": false}` (not `is_public`). Order this after the push because the first push creates the repo.

## Dockerfile recipe for an app with a compiled helper

- Give the helper its own builder stage (e.g. Rust `rust:1-bookworm`) and `COPY --from=helper-builder /.../helper /app/helper` in the runtime stage.
- To make dependency downloads cache independently of source edits, copy manifests first and create a stub source file when the toolchain demands one (e.g. `mkdir -p src && printf 'fn main() {}' > src/main.rs`), run the fetch/build-deps step, then copy real sources and rebuild.
- Set `ENV PATH=/app:$PATH` in the runtime stage if the main binary uses `exec.LookPath` to find the helper; verify with `command -v <helper>` inside the container, not just by checking the file exists.
- Keep runtime data at a single mounted path (`/config`), and let an entrypoint drop from root to the chosen uid/gid before `exec`ing the app.

## Local verification before publishing

- YAML: parse every workflow with `yaml.safe_load` (or a cached Go YAML module) and check the trigger and step count.
- Image: build one native-arch image for a smoke test. Install the distro Buildx plugin when it is missing and build with `docker buildx build --platform linux/amd64 --load -f docker/Dockerfile -t <image>:test .`; only fall back to `DOCKER_BUILDKIT=0 docker build ...` if installing is out of scope, and state clearly that only that architecture was verified locally.
- Container: run with a fresh host config directory owned by the runtime uid, then call the app's health endpoint and assert bundled tools are available from the health JSON if it exposes them.
- If the user names the deployment uid/gid (e.g. `PUID=568 PGID=568`), run the published image locally with those exact `-e PUID=... -e PGID=...` values and assert the entrypoint log and health endpoint before recommending the server run.
- Inside the container, check `command -v` for the main binary, helper, and external media tools; check that DB and key files in the mounted data dir are mode `0600` and owned by the runtime user.
- After the CI push, run `docker buildx imagetools inspect <ref>:<tag>` for each registry and confirm an OCI index listing both `linux/amd64` and `linux/arm64`; a missing or single-platform index means the multiarch push did not complete.
- Then pull each published tag from both registries and run the image locally; a green workflow is not proof that the manifest is present, public, and usable by the target uid. Check `command -v` for the helper inside the running container.
- Keep the test container on an unused host port; remove it after the checks so subsequent runs do not collide.
- Multiarch manifests stay a CI concern: report which architectures were not locally built rather than claiming the whole matrix as verified.

## Pitfalls

- Logging into two registries means two `docker/login-action` steps; a single login leaves one push unauthorized.
- If tag aliases are computed twice by hand, GHCR and Docker Hub drift. Emit them once with metadata-action and reuse the output.
- The Release workflow and the image workflow can both trigger on `v*`; that is intentional, but the image push must not depend on a Release asset existing.
- Do not merge an image-publishing workflow and push a release tag in one move: get the workflow onto its branch/target, verify CI, then let the user choose the version.
- A successful Docker Hub login followed by `insufficient_scope` on push means the token cannot write to the namespace in `images:`. Confirm `DOCKERHUB_USERNAME`, the token's read/write/delete scope, and that the image reference uses the token owner's account; a valid token cannot push into a differently named namespace.
- Build the Docker Hub visibility URL from `DOCKERHUB_USERNAME`, not `github.repository_owner`; hardcoding the GitHub owner flips the wrong repository after an otherwise successful push.
- Do not call the GitHub Packages `PATCH /user/packages/container/<name>` visibility API from a tag workflow for a public repo; it can return 404 and fail an otherwise successful release even though the images are already anonymous-pullable.
- Use `{"is_private": false}` in the Docker Hub repository PATCH body; `is_public` is not the field this API expects.
- Make the Docker Hub public flip conditional on the current `is_private` value; a blind PATCH adds a failing API call on repos the first push already created public.
