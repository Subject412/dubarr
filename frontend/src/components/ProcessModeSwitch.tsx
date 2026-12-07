import { cn } from '../lib/cn'
import { DEFAULT_SETTINGS } from '../lib/defaults'
import { helpIdFor } from '../lib/help-id'
import { useSaveSettings, useSettings } from '../lib/hooks'
import { SegmentedControl, type SegmentedOption } from './SegmentedControl'
import { InfoTip } from './ui'

/** A settings section that stores a Manual/Automatic process mode. */
export type ProcessModeSection = 'watch.options' | 'mux.options'

export type ProcessModeSwitchProps = {
  section: ProcessModeSection
  /** Visible label and accessible name: “Auto-approve” or “Auto-mux”. */
  label: string
  /** Explanation shown by the info button and wired via aria-describedby. */
  notice: string
  className?: string
}

type ProcessMode = 'manual' | 'automatic'

type ProcessModeSectionValue = { process_mode?: ProcessMode }

/** The segment labels name the effect: Off is Manual, On is Automatic. */
const OPTIONS: readonly SegmentedOption<ProcessMode>[] = [
  { value: 'manual', label: 'Off' },
  { value: 'automatic', label: 'On' },
]

/** The stored section, or the shipped default when the payload omits the mode. */
function defaultMode(section: ProcessModeSection): ProcessMode {
  return (DEFAULT_SETTINGS[section] as ProcessModeSectionValue).process_mode ?? 'manual'
}

/**
 * The Manual/Automatic posture for one settings section. Reads the stored value
 * (Manual when the legacy payload omits it), saves the complete section because
 * the settings decoder is strict, and keeps the caller's `notice` in the
 * accessibility tree as the control's description. `label` names the control
 * and the info button.
 */
export function ProcessModeSwitch({
  section,
  label,
  notice,
  className,
}: ProcessModeSwitchProps) {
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

  const helpId = helpIdFor(label)
  // A distinct id: InfoTip owns its tooltip id, so the always-present
  // description never collides with it.
  const tipId = `${helpId}-tip`

  return (
    <div className={cn('space-y-3', className)}>
      <div className="flex flex-wrap items-center gap-1.5">
        <SegmentedControl
          label={label}
          value={displayedMode}
          options={OPTIONS}
          onChange={choose}
          disabled={disabled}
          describedBy={helpId}
        />
        <InfoTip id={tipId} label={label} text={notice} />
      </div>
      <span id={helpId} data-testid="process-mode-notice" className="sr-only">
        {notice}
      </span>
      {settings.isError && (
        <p className="text-xs text-red-400" data-testid="process-mode-error">
          Could not load the process mode: {settings.error.message}
        </p>
      )}
      {save.error && (
        <p className="text-xs text-red-400" data-testid="process-mode-save-error">
          Could not save the process mode: {save.error.message}
        </p>
      )}
    </div>
  )
}
