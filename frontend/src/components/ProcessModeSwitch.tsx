import { cn } from '../lib/cn'
import { DEFAULT_SETTINGS } from '../lib/defaults'
import { useSaveSettings, useSettings } from '../lib/hooks'
import { Card } from './ui'

/** A settings section that stores a Manual/Automatic process mode. */
export type ProcessModeSection = 'watch.options' | 'mux.options'

type ProcessMode = 'manual' | 'automatic'

type ProcessModeSectionValue = { process_mode?: ProcessMode }

/** The stored section, or the shipped default when the payload omits the mode. */
function defaultMode(section: ProcessModeSection): ProcessMode {
  return (DEFAULT_SETTINGS[section] as ProcessModeSectionValue).process_mode ?? 'manual'
}

/**
 * The Manual/Automatic posture for one settings section. Reads the stored value
 * (Manual when the legacy payload omits it), saves the complete section because
 * the settings decoder is strict, and renders the caller's `notice` when
 * Automatic is showing. `ariaLabel` names the toggle group.
 */
export function ProcessModeSwitch({
  section,
  ariaLabel,
  notice,
}: {
  /** The settings key to write, e.g. `watch.options`. */
  section: ProcessModeSection
  /** The toggle group's accessible name. */
  ariaLabel: string
  /** The sentence under the switch while Automatic is showing. */
  notice: string
}) {
  const settings = useSettings()
  const save = useSaveSettings()
  const loaded = settings.data?.settings[section] as ProcessModeSectionValue | undefined
  const loadedMode = loaded?.process_mode ?? defaultMode(section)
  // While a save is in flight show the chosen value; on failure the pending
  // state ends and the displayed mode falls back to what the server still
  // holds, so the UI never claims a mode that was not stored.
  const pendingSection = save.variables?.[section] as ProcessModeSectionValue | undefined
  const displayedMode: ProcessMode = save.isPending
    ? (pendingSection?.process_mode ?? loadedMode)
    : loadedMode
  const settingsReady = !settings.isLoading && !settings.isError
  const disabled = !settingsReady || save.isPending

  const choose = (next: ProcessMode) => {
    if (next === displayedMode || disabled) return
    save.mutate({
      [section]: {
        ...(DEFAULT_SETTINGS[section] as Record<string, unknown>),
        ...(loaded ?? {}),
        process_mode: next,
      },
    })
  }

  return (
    <Card>
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <p className="text-sm font-medium text-zinc-200">Process mode</p>
          <p className="mt-1 text-xs text-zinc-500">
            Manual means nothing is processed without an operator approval.
          </p>
        </div>
        <div
          role="group"
          aria-label={ariaLabel}
          data-testid="process-mode-switch"
          className="flex rounded-lg border border-ink-700 p-0.5"
        >
          {(['manual', 'automatic'] as const).map((mode) => (
            <button
              key={mode}
              type="button"
              aria-pressed={displayedMode === mode}
              disabled={disabled}
              onClick={() => choose(mode)}
              className={cn(
                'rounded-md px-3 py-1 text-xs capitalize transition-colors disabled:opacity-60',
                displayedMode === mode
                  ? 'bg-accent-500/15 text-accent-300'
                  : 'text-zinc-400 hover:bg-ink-800 hover:text-zinc-100',
              )}
            >
              {mode}
            </button>
          ))}
        </div>
      </div>
      {settings.isError && (
        <p className="mt-3 text-xs text-red-400" data-testid="process-mode-error">
          Could not load the process mode: {settings.error.message}
        </p>
      )}
      {save.error && (
        <p className="mt-3 text-xs text-red-400" data-testid="process-mode-save-error">
          Could not save the process mode: {save.error.message}
        </p>
      )}
      {displayedMode === 'automatic' && (
        <p
          className="mt-3 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3 text-xs text-amber-300/90"
          data-testid="process-mode-notice"
        >
          {notice}
        </p>
      )}
    </Card>
  )
}
