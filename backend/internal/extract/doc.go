// Package extract implements the M3-1 extraction worker: it consumes
// approval-queue rows that the user approved (status 'extracting') and
// losslessly extracts the policy-selected donor audio tracks into a per-job
// staging directory under WORK_DIR for the vault pipeline (M3-2).
//
// # Status model
//
// M3-1 is additive and migration-free, so import_queue's status CHECK is the
// authority: only scanning, pending_approval, extracting, completed, ignored
// and failed are legal. The worker therefore uses this subset:
//
//	extracting  approved by the user, awaiting/under extraction (claim is a
//	            conditional UPDATE that only succeeds while the row is still
//	            extracting; a crash leaves the row here and the next boot
//	            reprocesses it after reaping its staging directory)
//	completed   extraction succeeded and the validated output is staged under
//	            WORK_DIR/extract/<id>/; M3-2 advances the row to vaulted
//	failed      extraction failed; error_message carries the reason and the
//	            staging directory has been removed
//
// A distinct 'extracted' or 'processing' status would need a migration and is
// deliberately not introduced.
//
// # Staging layout
//
// Output goes to {WORK_DIR}/extract/{import_id}/, never into
// the Vault. WORK_DIR is storage.paths.work_dir; when unset it falls back to
// DATA_DIR/temp, the path the seeded default names. On any failure the job
// directory is wiped; on success it is
// left in place for the vault pipeline unless a VaultHook is configured, in
// which case the hook owns the staged files and the row only completes when it
// returns nil.
//
// # Track selection and validation
//
// The approval records an explicit selection (selected_exports_json): one entry
// per donor track with ffprobe's container-wide stream index, the normalised
// language, the mux flag and any reusable vault track id. The worker extracts
// exactly the entries that are not a reuse, re-probes the donor, and fails the
// row clearly when a recorded index is gone or its language changed. There is no
// export-policy fallback. Reuse entries are not extracted: the vault hook births
// the mux job from the existing vault track. The extraction tool follows the
// donor's probe result, never its filename: Matroska/WebM (ffprobe format_name
// "matroska,webm") stays on mkvextract, whose audio-only ids are paired with the
// probed audio tracks positionally — never through ffprobe's container-wide
// stream index, which a video stream shifts — while every other container is
// copied stream-by-stream with ffmpeg -map 0:<index> -c copy into the same
// .mka shape. mkvextract writes an elementary stream, so that output is wrapped
// in a real Matroska container with ffmpeg -c copy before it is staged; the
// ffmpeg path muxes straight into Matroska. Neither step re-encodes the audio.
// mkvmerge's audio-count cross-check is Matroska-only. Each extracted
// file is re-probed: codec and channel count must match the donor track and the
// length must stay within DurationTolerance of that track's length — the
// selected stream's packet timeline measured in the donor (last packet end minus
// first packet start, keyed by container stream index). Only when the donor
// exposes no packet timing for that stream do the fallbacks apply, in this
// order: the track's own probe duration, mkvmerge's per-track value, a direct
// measure of the extracted track (Matroska only), and finally the container
// duration.
// The extracted file's own length is measured the same way, because ffprobe's
// duration for a raw elementary stream (a legacy .mka from before containers
// were written) is only a bitrate estimate; the probe's number is used only
// when the file exposes no packet timing. The worker is serialized
// (concurrency 1) and reaps staging directories left behind by a previous boot
// at startup.
package extract
