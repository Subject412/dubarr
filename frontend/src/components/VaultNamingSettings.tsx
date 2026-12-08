import type { VaultNaming } from '../lib/api'
import { helpIdFor } from '../lib/help-id'
import { settingsHelp } from '../lib/settings-help'
import {
  VAULT_NAMING_PRESET_KEYS,
  VAULT_NAMING_PRESETS,
  VAULT_TOKEN_LIST,
  namingPresetFor,
  previewEpisodeFile,
  previewMovieFile,
  validateEpisodeTemplate,
  validateMovieTemplate,
  type VaultNamingPreset,
} from '../lib/vault-naming'
import { Alert, Field, InfoTip, Input, Select } from './ui'

/**
 * The `vault.naming` card (#47): a named preset and the two file-name patterns,
 * with a live example that updates as the operator types.
 *
 * The folder is not set here: a track's folder comes from the arr library, whose
 * path already carries the title and season. Every string here says what the
 * setting does *inside* the vault. A pattern is text only — it cannot rename
 * anything until the operator previews and applies a plan on the Vault page —
 * and no control here can touch a video file. The preview is rendered in this
 * component from the same sample values the server validates with, so it costs
 * no request.
 */

/** Labels for the presets only: `custom` is a status, never a choice. */
const PRESET_LABELS: Record<keyof typeof VAULT_NAMING_PRESETS, string> = {
  arr: 'Arr style (recommended)',
  title_year: 'Title and year only',
  full: 'Full (all metadata and IDs)',
}

const FIELD_NAMES = ['movie_template', 'episode_template'] as const

/**
 * The server refuses an invalid section with one message naming the field it
 * rejected (`vault.naming: movie_template: …`). Put that message on the field
 * that caused it instead of at the bottom of the card.
 */
function serverFieldError(error: string, field: (typeof FIELD_NAMES)[number]): string | undefined {
  if (error === '') return undefined
  const match = new RegExp(`${field}:\\s*(.+)$`).exec(error)
  return match?.[1]
}

function namesAField(error: string): boolean {
  return FIELD_NAMES.some((field) => error.includes(`${field}:`))
}

export function VaultNamingSettings({
  value,
  onChange,
  error = '',
}: {
  value: VaultNaming
  /** Receives the whole section, so a preset can fill both patterns at once. */
  onChange: (next: VaultNaming) => void
  /** The save error from the card, if the server refused this section. */
  error?: string
}) {
  const movieError =
    serverFieldError(error, 'movie_template') ?? validateMovieTemplate(value.movie_template) ?? undefined
  const episodeError =
    serverFieldError(error, 'episode_template') ??
    validateEpisodeTemplate(value.episode_template) ??
    undefined

  const preset = namingPresetFor(value)
  const moviePreview = previewMovieFile(value) ?? 'Fix the movie pattern below to see an example.'
  const episodeFile = previewEpisodeFile(value)
  const episodePreview = episodeFile ?? 'Fix the episode pattern below to see an example.'

  const pickPreset = (next: VaultNamingPreset) => {
    // "Custom" is a state, not a choice: it describes patterns that match no
    // preset, which is why the select renders it as a disabled status option.
    // The guard stays anyway, so a value the control cannot produce is ignored
    // instead of overwriting what the operator wrote.
    if (next === 'custom') return
    onChange({ ...VAULT_NAMING_PRESETS[next] })
  }

  return (
    <div className="space-y-4">
      <Field
        label="Naming style"
        htmlFor="vault-naming-preset"
        hint="Pick a starting point; you can edit any pattern afterwards."
        help={settingsHelp('vault.naming', 'preset')}
      >
        <Select
          id="vault-naming-preset"
          value={preset}
          onChange={(event) => pickPreset(event.target.value as VaultNamingPreset)}
        >
          {/*
            Edited patterns match no preset, and a <select> whose value matches
            no option silently displays the first one — which would claim "Arr
            style". This disabled status option comes first so the control shows
            the state without offering it: a disabled option is announced as
            unavailable and skipped by the keyboard.
          */}
          {preset === 'custom' && (
            <option value="custom" disabled>
              Custom (edited)
            </option>
          )}
          {VAULT_NAMING_PRESET_KEYS.map((name) => (
            <option key={name} value={name}>
              {PRESET_LABELS[name]}
            </option>
          ))}
        </Select>
      </Field>

      <div data-testid="vault-naming-movie">
        <Field
          label="Movie file name"
          htmlFor="vault-naming-movie"
          hint="Dubarr adds the language suffix itself, so a pattern never ends in .mka."
          help={settingsHelp('vault.naming', 'movie_template')}
          labelAction={
            <InfoTip
              glyph="?"
              id={helpIdFor('Movie file name tokens')}
              label="Movie file name tokens"
              text={`Tokens: ${VAULT_TOKEN_LIST}`}
            />
          }
          error={movieError}
        >
          <Input
            id="vault-naming-movie"
            value={value.movie_template}
            spellCheck={false}
            onChange={(event) => onChange({ ...value, movie_template: event.target.value })}
          />
        </Field>
      </div>

      <div data-testid="vault-naming-episode">
        <Field
          label="Episode file name"
          htmlFor="vault-naming-episode"
          hint="Same tokens as a movie, plus season and episode numbers."
          help={settingsHelp('vault.naming', 'episode_template')}
          error={episodeError}
        >
          <div className="space-y-1.5">
            {episodeFile !== null && (
              <p
                data-testid="vault-naming-episode-example"
                className="font-mono text-xs text-zinc-400"
              >
                {episodeFile}
              </p>
            )}
            <Input
              id="vault-naming-episode"
              value={value.episode_template}
              spellCheck={false}
              aria-describedby={helpIdFor('Episode file name')}
              onChange={(event) => onChange({ ...value, episode_template: event.target.value })}
            />
          </div>
        </Field>
      </div>

      <div
        data-testid="vault-naming-preview"
        className="rounded-lg border border-ink-800 bg-ink-950/50 p-3"
      >
        <Field label="Preview" help={settingsHelp('vault.naming', 'preview')}>
          <div className="space-y-1 font-mono text-xs leading-relaxed text-zinc-300">
            <p data-testid="vault-naming-preview-movie" className="break-all">
              {moviePreview}
            </p>
            <p data-testid="vault-naming-preview-episode" className="break-all">
              {episodePreview}
            </p>
          </div>
        </Field>
        <p className="mt-2 text-xs text-zinc-500">
          The folder comes from your Radarr or Sonarr library — the arr path already carries the
          title and, for episodes, the season. These patterns set only the file name. This changes
          the inside of the Audio Vault only — your videos and audio files are never renamed, moved
          or re-encoded. Nothing changes until you press Preview changes on the Vault page and apply
          that plan.
        </p>
      </div>

      {error !== '' && !namesAField(error) && <Alert>{error}</Alert>}
    </div>
  )
}
