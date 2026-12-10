import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import type {
  ArrRadarrOptions,
  ArrSonarrOptions,
  AudioOptions,
  LanguagesPolicy,
  MuxOptions,
  SecurityOptions,
  SettingsKey,
  StoragePaths,
  SyncDefaults,
  SyncStrategy,
  TagSourceMode,
  TargetTagFilter,
  VaultNaming,
  VaultOptions,
  WatchOptions,
} from '../lib/api'
import { api } from '../lib/api'
import { currentStoragePaths, DEFAULT_SETTINGS as DEFAULTS, withLanguageGroups } from '../lib/defaults'
import { useSaveSettings, useSettings } from '../lib/hooks'
import { helpIdFor } from '../lib/help-id'
import { ORIGINAL_TOKEN_PRESETS, REFERENCE_TOKEN_PRESETS } from '../lib/language-presets'
import { settingsHelp } from '../lib/settings-help'
import {
  settingsChangeGroups,
  type SettingsChangeReport,
} from '../lib/settings-diff'
import { tagListHint } from '../lib/tag-filter-hint'
import {
  resolveSettingsSectionKey,
  SETTINGS_GROUPS,
  SETTINGS_SECTIONS,
  settingsSection,
  settingsSectionAlias,
  settingsSectionId,
  settingsSectionKeyFromId,
  settingsSectionsInGroup,
  type SettingsSectionKey,
} from '../lib/settings-sections'
import {
  PRESET_LABELS,
  PRESET_NAMES,
  PRESET_POSITIONS_PCT,
  type PresetPress,
} from '../lib/strategy'
import { ArrConnectionSection } from '../components/ArrConnections'
import { PathField } from '../components/PathPicker'
import { NumberField, SectionForm, type SectionFormProps } from '../components/SettingsSection'
import { StrategyEditor } from '../components/StrategyEditor'
import { TranscodeRulesEditor } from '../components/TranscodeRulesEditor'
import { UnsavedChangesGuard } from '../components/UnsavedChangesGuard'
import { VaultNamingSettings } from '../components/VaultNamingSettings'
import { LanguageTagBackfillDialog } from '../components/vault/LanguageTagBackfillDialog'
import { ReferenceCompressionDialog } from '../components/vault/ReferenceCompressionDialog'
import {
  Alert,
  Button,
  Card,
  Field,
  InfoTip,
  PageHeader,
  Select,
  Spinner,
  StringListEditor,
  Toggle,
} from '../components/ui'

/**
 * The three tag sources the Processing Gate reads, all of them live. The sync
 * worker hands Radarr/Sonarr metadata to every job (`Arr: gate.ArrMetadata{…}`
 * in `syncworker/worker.go`) and `gate.Rule.Classify` consults `SourceMode`:
 * `filename` matches the Target filename, `arr` matches the *arr tags and root
 * folders, `both` requires the filename tags *and* the arr criteria.
 */
const TAG_SOURCE_OPTIONS: ReadonlyArray<{ value: TagSourceMode; label: string }> = [
  { value: 'filename', label: 'Filename tags' },
  { value: 'arr', label: '*arr metadata' },
  { value: 'both', label: 'Both' },
]

/** What each source actually reads, the way the gate applies it (D11 rule). */
const TAG_SOURCE_HINTS: Record<TagSourceMode, string> = {
  filename: 'Only tags in the Target filename are matched.',
  arr: 'Only Radarr/Sonarr tags and root folders are matched. Filename tags are ignored.',
  both: 'A file must pass the filename tags and the *arr criteria.',
}

/**
 * How long the scroll-spy ignores its own entries after a programmatic
 * `scrollIntoView`. A click-scroll passes several cards through the top of
 * `main`; applying an entry mid-scroll would steal the highlight from the card
 * the operator just picked. Deep links open the same window.
 */
const SCROLL_SPY_CLICK_SUPPRESS_MS = 500

/**
 * Registry position of every card, so the unsaved dialog can save the dirty
 * forms in the order the page renders them. Saves run one after another and
 * each one re-seeds the envelope, so a stable order keeps the sequence
 * predictable (Storage before Mux, the two sync cards in registry order).
 */
const SECTION_ORDER = new Map<string, number>(
  SETTINGS_SECTIONS.map((section, index) => [section.key, index] as const),
)

/** A rendered card's key, derived from the registry so the render map is exhaustive. */
type SettingsCardKey = (typeof SETTINGS_SECTIONS)[number]['key']

/**
 * The source selector plus the *arr criteria editors. All three sources are
 * choosable; the stored arrays are patched, never rebuilt, so switching modes
 * keeps the other mode's criteria intact.
 */
function TagSourceFields({
  filter,
  onChange,
}: {
  filter: TargetTagFilter
  onChange: (next: TargetTagFilter) => void
}) {
  const mode = filter.source_mode ?? 'filename'
  const arrActive = mode !== 'filename'
  const noCriteria =
    (filter.required_arr_tags ?? []).length === 0 &&
    (filter.excluded_arr_tags ?? []).length === 0 &&
    (filter.root_folder_paths ?? []).length === 0

  return (
    <>
      <Field
        label="Tag source"
        htmlFor="tag-source-mode"
        hint={TAG_SOURCE_HINTS[mode]}
        help={settingsHelp('target.tag_filter', 'source_mode')}
      >
        <Select
          id="tag-source-mode"
          value={mode}
          onChange={(event) =>
            onChange({ ...filter, source_mode: event.target.value as TagSourceMode })
          }
        >
          {TAG_SOURCE_OPTIONS.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </Select>
      </Field>
      {arrActive && (
        <>
          {/* D-TAGS: arr/both with no stored criteria is a legitimate choice,
              not a broken form — an empty list matches every title the gate has
              arr metadata for. Say so; never invent default tags. Enforcement
              is always on (ADR-0012), only a criterion can narrow it. */}
          <div className="space-y-1.5 rounded-lg border border-ink-700 bg-ink-800/50 px-3 py-2 text-sm text-zinc-400">
            {noCriteria && (
              <p role="note" aria-label="Empty *arr criteria">
                No *arr criteria are stored, so this source matches every title Dubarr has
                matched to a Radarr/Sonarr entry. Add a required tag, an excluded tag or a root
                folder to narrow it — Dubarr does not fill in default tags.
              </p>
            )}
            <p>Files Dubarr has not matched to a Radarr/Sonarr title are rejected.</p>
          </div>
          <StringListEditor
            label="Required *arr tags"
            inputLabel="Add required *arr tag"
            values={filter.required_arr_tags ?? []}
            onChange={(required_arr_tags) => onChange({ ...filter, required_arr_tags })}
            emptyText="No required *arr tags — any matched *arr title passes."
            help={settingsHelp('target.tag_filter', 'required_arr_tags')}
          />
          <StringListEditor
            label="Excluded *arr tags"
            inputLabel="Add excluded *arr tag"
            values={filter.excluded_arr_tags ?? []}
            onChange={(excluded_arr_tags) => onChange({ ...filter, excluded_arr_tags })}
            hint="Must not contain — any listed tag rejects the title."
            emptyText="No excluded *arr tags — no *arr title is rejected by this list."
            help={settingsHelp('target.tag_filter', 'excluded_arr_tags')}
          />
          <div className="space-y-1">
            <StringListEditor
              label="Root folders"
              inputLabel="Add root folder"
              values={filter.root_folder_paths ?? []}
              onChange={(root_folder_paths) => onChange({ ...filter, root_folder_paths })}
              placeholder="/media/movies"
              hint="Allowlist of *arr root folders — empty means any folder."
              help={settingsHelp('target.tag_filter', 'root_folder_paths')}
            />
            {/* A plain text list: the local path picker browses this machine,
                not the Radarr/Sonarr host, so it would pick the wrong folder. */}
            <p className="text-xs text-zinc-500">
              Type the paths here — the local path picker browses this machine, not the *arr host.
            </p>
          </div>
        </>
      )}
    </>
  )
}

/**
 * The Mux options card also owns the `storage.paths.output_dir` control — the
 * folder `separate` writes to. Carrying both sections in the draft lets one
 * save post them in a single map, so `settings.Apply` stores the folder and its
 * mode in one transaction.
 */
type MuxSectionDraft = {
  mux: MuxOptions
  paths: StoragePaths
}

function Section<T extends object>(props: SectionFormProps<T>) {
  const { title, description } = settingsSection(props.sectionKey)
  return (
    <SectionForm
      {...props}
      renderChrome={({ actions, body }) => (
        <Card
          id={settingsSectionId(props.sectionKey)}
          title={title}
          description={description}
          actions={actions}
          scrollMarginClassName="scroll-mt-16"
        >
          {body}
        </Card>
      )}
    />
  )
}

/**
 * Seeds the analysis mode a `sync.defaults` row written before U-WIN.6 does not
 * carry, and repairs an empty one. 'windows' is the compiled default
 * (settings.DefaultAnalysisSource), mirrored by DEFAULTS['sync.defaults'] and
 * the select's own fallback. Anything that is not a real mode renders as the
 * default, so the control is never blank — the finding-4 symptom.
 */
function withAnalysisSource(section: SyncDefaults): SyncDefaults {
  const mode = section.analysis_source
  return { ...section, analysis_source: mode === 'windows' || mode === 'full' ? mode : 'windows' }
}

/**
 * The stored checkpoint positions, read back (U09, D-CKPT shape B).
 *
 * Both percent lists used to be free-text editors here. A typed list could
 * silently disagree with the starting point shown in Matching techniques — the
 * card's draft stayed dirty across a preset press, so the label and the list
 * drifted apart and the next save wrote the typed list back over the preset.
 * The preset is now the only way to move the list, and this card reads it out:
 * how many checkpoints, where they sit, whether they are the list a preset
 * writes, and — for a stored list that matches no preset — exactly that, rather
 * than an empty card or a control the operator cannot reconcile.
 *
 * `preview_positions_pct` is deliberately not shown: nothing reads it, and the
 * removal leaves it stored and unchanged.
 */
function CheckpointPositionsSummary({ positions }: { positions: number[] }) {
  const preset = PRESET_NAMES.find((name) => {
    const candidate = PRESET_POSITIONS_PCT[name]
    return (
      candidate !== undefined &&
      candidate.length === positions.length &&
      candidate.every((value, index) => value === positions[index])
    )
  })
  const pointWord = positions.length === 1 ? 'checkpoint' : 'checkpoints'
  // Only Fast and Balanced write the positions — PRESET_POSITIONS_PCT has no
  // entry for Maximum accuracy, whose press changes the method list and
  // switches cut handling on. The note offers exactly those two, and says what
  // the third does instead: naming Maximum accuracy as a way to set the list
  // sent the operator to a press that left it where it was. This is the same
  // split the strategy card's own note draws, so the two cards never disagree.
  const presetsPath = 'press Fast or Balanced in Matching techniques to set them'
  const maximumAccuracyNote =
    'Maximum accuracy leaves them alone — it also switches cut handling on'

  if (positions.length === 0) {
    return (
      <div
        data-testid="checkpoint-positions"
        className="rounded-lg border border-ink-700 bg-ink-800/50 px-3 py-2 text-sm text-zinc-400"
      >
        <p role="note" data-testid="checkpoint-positions-custom">
          No checkpoint positions are stored — {presetsPath}; a press there writes the
          positions in one go with the methods. {maximumAccuracyNote}.
        </p>
      </div>
    )
  }

  return (
    <div
      data-testid="checkpoint-positions"
      className="space-y-1 rounded-lg border border-ink-700 bg-ink-800/50 px-3 py-2 text-sm"
    >
      <p className="text-zinc-200">
        <span data-testid="checkpoint-positions-count" className="font-medium">
          {positions.length}
        </span>{' '}
        {pointWord} measured at{' '}
        <span data-testid="checkpoint-positions-value">{positions.join(', ')} %</span>
        {preset ? ` — the ${PRESET_LABELS[preset]} positions.` : ' — a stored list.'}
      </p>
      {!preset && (
        <p role="note" data-testid="checkpoint-positions-custom" className="text-zinc-400">
          This list matches no preset, so the starting point in Matching techniques does not
          describe it. Checkpoints are measured along the film at fixed percentages and a
          starting point sets them — {presetsPath}. {maximumAccuracyNote}.
        </p>
      )}
      <p className="text-xs text-zinc-500">
        Checkpoints are measured along the film at fixed percentages — six for Balanced, three
        for Fast. The preset sets them; they are no longer edited here.
      </p>
    </div>
  )
}

export function SettingsPage() {
  const settings = useSettings()
  const saveSettings = useSaveSettings()
  const [exportError, setExportError] = useState('')
  const [exporting, setExporting] = useState(false)
  const [watchRestartNotice, setWatchRestartNotice] = useState(false)

  // Every form reports its own changes by its own section key. The page keeps
  // the latest report per form in a ref (typing must not re-render the page) and
  // a form-keyed dirty set, so saving one form cannot clear another form that
  // lives on the same card. A clean edit removes both; a reverted edit therefore
  // leaves no dialog and no empty group.
  const reportsRef = useRef(new Map<SettingsSectionKey, SettingsChangeReport>())
  const [dirtyForms, setDirtyForms] = useState<ReadonlySet<SettingsSectionKey>>(
    () => new Set(),
  )
  const markSectionDirty = useCallback(
    (key: SettingsSectionKey, dirty: boolean, report?: SettingsChangeReport) => {
      if (dirty && report) reportsRef.current.set(key, report)
      else reportsRef.current.delete(key)
      setDirtyForms((current) => {
        if (current.has(key) === dirty) return current
        const next = new Set(current)
        if (dirty) next.add(key)
        else next.delete(key)
        return next
      })
    },
    [],
  )
  const dirtyProps = { onDirtyChange: markSectionDirty }
  const dirty = dirtyForms.size > 0

  const flagWatchRestart = () => setWatchRestartNotice(true)

  const data = settings.data?.settings
  // The envelope the server last returned. Save and leave runs several saves in
  // a row; a save that rebuilds a section it does not render must read this, not
  // the render-time `data`, or it reverts the section saved moments earlier.
  const latestSettingsRef = useRef<Record<string, unknown> | undefined>(data)
  useEffect(() => {
    latestSettingsRef.current = data
  }, [data])

  // A preset press in the Matching techniques card also rewrites the checkpoint
  // positions, and those belong to `sync.defaults` (D4a: Fast measures fewer
  // points). The editor cannot reach another card's draft, so the press is held
  // here: it seeds the Sync defaults card through its value, and whichever of the
  // two cards saves next sends BOTH sections in one PUT. One payload is one
  // transaction on the server (settings.Store.Apply validates everything before
  // writing anything), so the stored state can never hold half a preset — the
  // `preset:"fast"` over six points this replaced. The press is dropped once it
  // is stored, or when the editor withdraws it (`onPreset(null)`).
  const [presetPress, setPresetPress] = useState<PresetPress | null>(null)
  // Mirror read by the save functions. Save and leave runs its saves after the
  // press state has been committed, and the first pair save clears this ref
  // synchronously so the second sync card does not write the pair again.
  const presetPressRef = useRef<PresetPress | null>(null)

  // The language-tag backfill is an explicit vault action, not a settings
  // draft: its button lives in the Vault options card but never rides a save.
  const [backfillOpen, setBackfillOpen] = useState(false)
  // Reference compression is the same kind of explicit action (#327): enabled
  // whether the ingest setting is on or off, and independent of the draft.
  const [compressOpen, setCompressOpen] = useState(false)

  // The analysis mode is a `sync.defaults` field, and a row stored before
  // U-WIN.6 carries no analysis_source. The card is seeded with the compiled
  // default (the same 'windows' the select falls back to, and the same value as
  // DEFAULTS['sync.defaults'] / settings.DefaultAnalysisSource) so the control
  // is never blank and an untouched save sends the mode it displays instead of
  // leaving the key out of the section. The memo keeps the object identity
  // stable: Section re-seeds its draft whenever the value prop changes.
  const syncDefaultsBase = useMemo(
    () =>
      withAnalysisSource(
        (data?.['sync.defaults'] as SyncDefaults | undefined) ?? DEFAULTS['sync.defaults'],
      ),
    [data],
  )

  const syncDefaults = useMemo(
    () =>
      presetPress?.positions
        ? { ...syncDefaultsBase, checkpoint_positions_pct: presetPress.positions }
        : syncDefaultsBase,
    [syncDefaultsBase, presetPress],
  )

  // Both sections the Mux card writes. The memo keeps the object identity
  // stable: Section re-seeds its draft whenever the value prop changes.
  const muxSection = useMemo<MuxSectionDraft>(
    () => ({
      mux: (data?.['mux.options'] as MuxOptions | undefined) ?? DEFAULTS['mux.options'],
      paths: (data?.['storage.paths'] as StoragePaths | undefined) ?? DEFAULTS['storage.paths'],
    }),
    [data],
  )

  // The Languages card saves one complete section: the three groups and the
  // booleans. The memo keeps the object identity stable, so the card only
  // re-seeds on a real server change.
  const languagesSection = useMemo<LanguagesPolicy>(
    () =>
      withLanguageGroups(
        (data?.['languages.policy'] as LanguagesPolicy | undefined) ??
          DEFAULTS['languages.policy'],
      ),
    [data],
  )

  // The Radarr/Sonarr options forms live inside the product cards. A section
  // served from a pre-0.9 row may omit the toggle; the shipped default is
  // merged in so the switch is never undefined, and the memo keeps the identity
  // stable so SectionForm only re-seeds on a real server change.
  const radarrOptions = useMemo<ArrRadarrOptions>(
    () => ({
      ...DEFAULTS['arr.radarr.options'],
      ...(data?.['arr.radarr.options'] as Partial<ArrRadarrOptions> | undefined),
    }),
    [data],
  )
  const sonarrOptions = useMemo<ArrSonarrOptions>(
    () => ({
      ...DEFAULTS['arr.sonarr.options'],
      ...(data?.['arr.sonarr.options'] as Partial<ArrSonarrOptions> | undefined),
    }),
    [data],
  )

  // A security row served before #533 carries no trusted_proxies; the shipped
  // empty list is merged in so an untouched save sends `[]` instead of leaving
  // the key out of the section. The memo keeps the object identity stable, so
  // the card only re-seeds on a real server change.
  const securityOptions = useMemo<SecurityOptions>(
    () => ({
      ...DEFAULTS['security.options'],
      ...(data?.['security.options'] as Partial<SecurityOptions> | undefined),
    }),
    [data],
  )

  // Category navigation lives in the URL (`/settings?section=<key>`) so the
  // location is shareable and browser back/forward keeps working. Cards are
  // only scrolled, never remounted, so unsaved drafts survive a switch.
  const [searchParams, setSearchParams] = useSearchParams()
  const sectionParam = searchParams.get('section')
  // A legacy `?section=arr.connections` link resolves to the Radarr card.
  const activeSection = resolveSettingsSectionKey(sectionParam)
  const activeSectionRef = useRef<SettingsSectionKey | null>(activeSection)
  // URL writes made by the observer itself must not scroll the page again.
  const scrollFromObserver = useRef<SettingsSectionKey | null>(null)
  // Programmatic scrolling fires observer entries; ignore them briefly so the
  // explicit selection is not immediately overwritten.
  const ignoreObserverUntil = useRef(0)
  const sectionsReady = Boolean(data)

  useEffect(() => {
    if (!activeSection) return
    activeSectionRef.current = activeSection
    if (scrollFromObserver.current === activeSection) {
      scrollFromObserver.current = null
      return
    }
    const target = document.getElementById(settingsSectionId(activeSection))
    if (!target) return
    ignoreObserverUntil.current = Date.now() + SCROLL_SPY_CLICK_SUPPRESS_MS
    target.scrollIntoView?.({ block: 'start' })
  }, [activeSection, sectionsReady])

  // Scrolling manually through the page keeps the submenu highlight and the
  // URL in step, without adding history entries.
  useEffect(() => {
    if (!sectionsReady || typeof IntersectionObserver === 'undefined') return
    const nodes = SETTINGS_SECTIONS.map((section) =>
      document.getElementById(settingsSectionId(section.key)),
    ).filter((node): node is HTMLElement => Boolean(node))
    if (nodes.length === 0) return

    // The authenticated shell makes `main` the scroll container, so the spy
    // measures against it rather than the viewport. Outside the shell (the
    // standalone/test fallback) there is no `main`, and `null` keeps the
    // viewport as the root.
    const main = document.querySelector('main')
    const observer = new IntersectionObserver(
      (entries) => {
        if (Date.now() < ignoreObserverUntil.current) return
        const topmost = entries
          .filter((entry) => entry.isIntersecting)
          .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top)[0]
        const key = topmost ? settingsSectionKeyFromId(topmost.target.id) : null
        if (!key || key === activeSectionRef.current) return
        activeSectionRef.current = key
        scrollFromObserver.current = key
        setSearchParams({ section: key }, { replace: true })
      },
      {
        root: main instanceof HTMLElement ? main : null,
        rootMargin: '0px 0px -60% 0px',
      },
    )
    nodes.forEach((node) => observer.observe(node))
    return () => observer.disconnect()
  }, [sectionsReady, setSearchParams])

  /**
   * Every settings write goes through here, so the next save of a save-and-leave
   * loop sees the envelope the server just returned rather than the render-time
   * snapshot it was created with. Without this a later save that rebuilds a
   * section it does not render reverts the one saved moments earlier.
   */
  const putSettings = (map: Record<string, unknown>) =>
    saveSettings.mutateAsync(map).then((envelope) => {
      latestSettingsRef.current = envelope.settings
      return envelope
    })

  const latestSection = <T,>(key: SettingsKey): T | undefined =>
    latestSettingsRef.current?.[key] as T | undefined

  const save = (key: SettingsKey, value: object) => putSettings({ [key]: value })

  /**
   * Storage saves the three paths this card renders and nothing else. A payload
   * from an older build may still carry `media_roots`; echoing it back would be
   * a 400 on the server's strict decode, so the card never sends it. The fourth
   * field (`output_dir`) belongs to the Mux card, so it is read from the latest
   * envelope — not the card's page-load snapshot, which a Mux save in between
   * has outgrown.
   */
  const saveStorageSection = (_key: SettingsKey, value: StoragePaths) => {
    const draft = currentStoragePaths(value)
    const other = currentStoragePaths(
      latestSection<StoragePaths>('storage.paths') ?? DEFAULTS['storage.paths'],
    )
    return putSettings({
      'storage.paths': {
        ...other,
        watch_dir: draft.watch_dir,
        vault_dir: draft.vault_dir,
        work_dir: draft.work_dir,
      },
    })
  }

  /**
   * The Mux card edits `mux.options` and one `storage.paths` field, so its save
   * posts both sections in one map: one PUT, one server transaction. The rest
   * of `storage.paths` comes from the latest envelope, not from the card's
   * page-load snapshot — a Storage save in between is not reverted. Only the
   * field this card renders (`output_dir`) is taken from its draft.
   */
  const saveMuxSection = (_key: SettingsKey, value: MuxSectionDraft) =>
    putSettings({
      'mux.options': value.mux,
      'storage.paths': {
        ...currentStoragePaths(
          latestSection<StoragePaths>('storage.paths') ?? DEFAULTS['storage.paths'],
        ),
        output_dir: value.paths.output_dir,
      },
    })

  /**
   * The two cards a preset press can touch. With a press staged the save carries
   * the pair — `sync.strategy` from whichever card is saving, the positions from
   * the press — so one user action stores both sections or neither. The payload
   * is one PUT because the store applies it in a single transaction; two PUTs
   * would leave a window in which one half is stored.
   *
   * The press is read from a ref: Save and leave may run seconds after the
   * press, and the first pair save must clear it before the second sync card
   * saves, so the loop does not write the pair twice.
   */
  const savePresetSection = (key: SettingsKey, value: object) => {
    const press = presetPressRef.current
    if (!press) return save(key, value)
    const stored = withAnalysisSource(
      latestSection<SyncDefaults>('sync.defaults') ?? DEFAULTS['sync.defaults'],
    )
    const strategy = key === 'sync.strategy' ? (value as SyncStrategy) : press.strategy
    // A press without positions (Maximum accuracy) still leaves the defaults
    // section exactly as stored, so the pair stays complete either way.
    const defaults =
      key === 'sync.defaults'
        ? (value as SyncDefaults)
        : {
            ...stored,
            checkpoint_positions_pct: press.positions ?? stored.checkpoint_positions_pct,
          }
    return putSettings({ 'sync.strategy': strategy, 'sync.defaults': defaults }).then(
      (envelope) => {
        presetPressRef.current = null
        return envelope
      },
    )
  }

  /** A press that leaves the positions alone is complete on its own. */
  const stagePreset = (press: PresetPress | null) => {
    const staged = press?.positions ? press : null
    presetPressRef.current = staged
    setPresetPress(staged)
  }

  /** Every changed field grouped by card, ordered by the registry. */
  const getChanges = useCallback(
    () => settingsChangeGroups([...reportsRef.current.values()]),
    [],
  )

  /**
   * Saves every dirty form in registry order and stops at the first failure,
   * naming the card whose save failed. Each report saves through its own card's
   * path, so the mux and preset pairs stay one PUT.
   */
  const saveAllChanges = useCallback(
    async (onSaving: (sectionTitle: string) => void) => {
      // A form key (`arr.radarr.options`) is not a card key; alias it to the
      // card whose position it shares, or it would sort ahead of the registry.
      const orderOf = (key: SettingsSectionKey) =>
        SECTION_ORDER.get(settingsSectionAlias(key) ?? key) ?? 0
      const reports = [...reportsRef.current.values()]
        .filter((report) => report.diff.length > 0)
        .sort(
          (left, right) =>
            orderOf(left.key) - orderOf(right.key) || left.key.localeCompare(right.key),
        )
      for (const report of reports) {
        const { title } = settingsSection(report.key)
        onSaving(title)
        try {
          await report.save()
        } catch (err) {
          const detail = err instanceof Error ? err.message : 'could not save section'
          throw new Error(`Could not save ${title}: ${detail}`)
        }
      }
    },
    [],
  )

  /**
   * One card per registry key. The bodies are unchanged from the flat list this
   * replaced: only the container moved, so the page renders in registry order
   * and a new card cannot be added without a case here (the `never` default).
   */
  const renderSettingsCard = (key: SettingsCardKey) => {
    if (!data) return null
    switch (key) {
      case 'storage.paths':
        return (
          <Section<StoragePaths>
            sectionKey="storage.paths"
            value={(data['storage.paths'] as StoragePaths) ?? DEFAULTS['storage.paths']}
            save={saveStorageSection}
            {...dirtyProps}
            onSaved={(saved, previous) => {
              if (saved.watch_dir !== previous.watch_dir) flagWatchRestart()
            }}
          >
            {(draft, update) => (
              <>
                <div className="grid gap-4 md:grid-cols-2">
                  <PathField
                    label="Watch folder"
                    hint="Incoming donor media — picked up once its size is stable across two checks."
                    help={settingsHelp('storage.paths', 'watch_dir')}
                    value={draft.watch_dir}
                    onChange={(watch_dir) => update({ watch_dir })}
                  />
                  <PathField
                    label="Audio Vault"
                    hint="Write-once archive of extracted tracks, kept outside your video library."
                    help={settingsHelp('storage.paths', 'vault_dir')}
                    value={draft.vault_dir}
                    onChange={(vault_dir) => update({ vault_dir })}
                  />
                  <PathField
                    label="Temp folder"
                    help={settingsHelp('storage.paths', 'work_dir')}
                    value={draft.work_dir}
                    onChange={(work_dir) => update({ work_dir })}
                  />
                </div>
              </>
            )}
          </Section>
        )

      case 'vault.naming':
        return (
          <Section<VaultNaming>
            sectionKey="vault.naming"
            value={(data['vault.naming'] as VaultNaming) ?? DEFAULTS['vault.naming']}
            save={save}
            {...dirtyProps}
            errorInBody
          >
            {(draft, update, error) => (
              <VaultNamingSettings value={draft} onChange={update} error={error} />
            )}
          </Section>
        )

      case 'vault.options':
        return (
          <Section<VaultOptions>
            sectionKey="vault.options"
            value={(data['vault.options'] as VaultOptions) ?? DEFAULTS['vault.options']}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <Toggle
                  label="Compress reference-only tracks"
                  description="Opus at import only; dub tracks and existing vault files are unchanged."
                  help={settingsHelp('vault.options', 'compress_references')}
                  checked={draft.compress_references}
                  onChange={(compress_references) => update({ compress_references })}
                />
                <div className="border-t border-ink-800 pt-4">
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <div className="flex items-center gap-1.5">
                        <p className="text-sm font-medium text-zinc-200">
                          Compress existing references
                        </p>
                        <InfoTip
                          id={helpIdFor('Compress existing references')}
                          label="Compress existing references"
                          text={settingsHelp('vault.options', 'reference_compression') ?? ''}
                        />
                      </div>
                      <p className="mt-0.5 max-w-xl text-xs text-zinc-500">
                        Re-encode archived reference-only tracks to the same Opus 96 kbps stereo
                        target new ingests use. Preview first; nothing is written until you apply
                        the plan.
                      </p>
                    </div>
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      onClick={() => setCompressOpen(true)}
                    >
                      Compress existing references
                    </Button>
                  </div>
                </div>
                <div className="border-t border-ink-800 pt-4">
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <div className="flex items-center gap-1.5">
                        <p className="text-sm font-medium text-zinc-200">Write language tags</p>
                        <InfoTip
                          id={helpIdFor('Write language tags')}
                          label="Write language tags"
                          text={settingsHelp('vault.options', 'language_backfill') ?? ''}
                        />
                      </div>
                      <p className="mt-0.5 max-w-xl text-xs text-zinc-500">
                        For archived tracks saved before Dubarr tagged them. Preview first; nothing is
                        written until you apply the plan.
                      </p>
                    </div>
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      onClick={() => setBackfillOpen(true)}
                    >
                      Write language tags
                    </Button>
                  </div>
                </div>
              </>
            )}
          </Section>
        )

      case 'languages.policy':
        return (
          <Section<LanguagesPolicy>
            sectionKey="languages.policy"
            value={languagesSection}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <StringListEditor
                  label="Donor languages"
                  inputLabel="Add donor language"
                  values={draft.donor_languages ?? []}
                  onChange={(donor_languages) => update({ donor_languages })}
                  placeholder="pol"
                  help={settingsHelp('languages.policy', 'donor_languages')}
                  presets={ORIGINAL_TOKEN_PRESETS}
                />
                <StringListEditor
                  label="Target languages"
                  inputLabel="Add target language"
                  values={draft.target_languages ?? []}
                  onChange={(target_languages) => update({ target_languages })}
                  placeholder="pol"
                  help={settingsHelp('languages.policy', 'target_languages')}
                  presets={ORIGINAL_TOKEN_PRESETS}
                />
                <StringListEditor
                  label="Reference languages"
                  inputLabel="Add reference language"
                  values={draft.reference_languages ?? []}
                  onChange={(reference_languages) => update({ reference_languages })}
                  placeholder="eng"
                  help={settingsHelp('languages.policy', 'reference_languages')}
                  presets={REFERENCE_TOKEN_PRESETS}
                />
                <Toggle
                  label="Prefer original language as reference"
                  help={settingsHelp('languages.policy', 'prefer_original_language')}
                  checked={draft.prefer_original_language}
                  onChange={(prefer_original_language) => update({ prefer_original_language })}
                />
              </>
            )}
          </Section>
        )

      case 'sync.defaults':
        return (
          <Section<SyncDefaults>
            sectionKey="sync.defaults"
            value={syncDefaults}
            save={savePresetSection}
            onSaved={() => setPresetPress(null)}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <div className="grid gap-4 md:grid-cols-3">
                  <NumberField
                    label="Max offset"
                    unit="s"
                    min={1}
                    max={3600}
                    hint="1–3600 s."
                    boundsMessage="Max offset must be between 1 and 3600 seconds."
                    value={draft.max_offset_sec}
                    onChange={(max_offset_sec) => update({ max_offset_sec })}
                    help={settingsHelp('sync.defaults', 'max_offset_sec')}
                  />
                  <NumberField
                    label="Checkpoint window"
                    unit="s"
                    min={1}
                    max={600}
                    hint="1–600 s."
                    boundsMessage="Checkpoint window must be between 1 and 600 seconds."
                    value={draft.checkpoint_window_sec}
                    onChange={(checkpoint_window_sec) => update({ checkpoint_window_sec })}
                    help={settingsHelp('sync.defaults', 'checkpoint_window_sec')}
                  />
                  {/* A row stored before U-WIN.6 has no analysis_source; the
                      card is seeded with the compiled default, and the select
                      falls back to it too, so a blank control (the
                      finding-4 symptom) cannot happen. */}
                  <Field
                    label="Analysis source"
                    htmlFor="sync-analysis-source"
                    help={settingsHelp('sync.defaults', 'analysis_source')}
                  >
                    <Select
                      id="sync-analysis-source"
                      value={draft.analysis_source ?? 'windows'}
                      onChange={(event) =>
                        update({
                          analysis_source: event.target.value === 'full' ? 'full' : 'windows',
                        })
                      }
                    >
                      <option value="windows">Windows</option>
                      <option value="full">Full</option>
                    </Select>
                  </Field>
                  {/* A row stored before U-DSP.8 has no parallel_checkpoints
                      key, so the control falls back to the shipped default
                      instead of rendering an empty worker count. */}
                  <NumberField
                    label="Parallel checkpoints"
                    value={draft.parallel_checkpoints ?? 1}
                    onChange={(parallel_checkpoints) => update({ parallel_checkpoints })}
                    help={settingsHelp('sync.defaults', 'parallel_checkpoints')}
                    min={1}
                    max={8}
                    hint="1–8 workers."
                    boundsMessage="parallel_checkpoints must be 1..8"
                  />
                  {/* A retired preview window is intentionally absent: ADR-0030
                    fixes the Preview Sample at six minutes. */}
                </div>
                {/* U09 (D-CKPT, shape B): the two percent lists are read back,
                    never edited. The stored values and their defaults are
                    untouched — a preset is the only way to move them. */}
                <CheckpointPositionsSummary positions={draft.checkpoint_positions_pct ?? []} />
              </>
            )}
          </Section>
        )

      case 'sync.strategy':
        return (
          <Section<SyncStrategy>
            sectionKey="sync.strategy"
            value={(data['sync.strategy'] as SyncStrategy) ?? DEFAULTS['sync.strategy']}
            save={savePresetSection}
            onSaved={() => setPresetPress(null)}
            errorInBody
            {...dirtyProps}
          >
            {(draft, update, error) => (
              <StrategyEditor
                draft={draft}
                update={update}
                error={error}
                presetPending={presetPress !== null}
                onPreset={stagePreset}
              />
            )}
          </Section>
        )

      case 'mux.options':
        return (
          <Section<MuxSectionDraft>
            sectionKey="mux.options"
            value={muxSection}
            save={saveMuxSection}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <Field
                  label="Output mode"
                  htmlFor="mux-output-mode"
                  hint="Replace overwrites the target in place; separate writes to the mux output folder."
                  help={settingsHelp('mux.options', 'output_mode')}
                >
                  <Select
                    id="mux-output-mode"
                    value={draft.mux.output_mode ?? 'replace'}
                    onChange={(event) =>
                      update({
                        mux: {
                          ...draft.mux,
                          output_mode:
                            event.target.value === 'separate' ? 'separate' : 'replace',
                        },
                      })
                    }
                  >
                    <option value="replace">Replace the target in place</option>
                    <option value="separate">Write to the mux output folder</option>
                  </Select>
                </Field>
                {/* The control follows the card's draft mode, so picking
                    `separate` reveals it before Save. Hiding it never clears
                    `draft.paths.output_dir`, which is still what one Save
                    sends. */}
                <PathField
                  label="Mux output folder"
                  hint="Where <name>.dubarr.mkv is written in separate mode; the target is left untouched."
                  help={settingsHelp('storage.paths', 'output_dir')}
                  hidden={(draft.mux.output_mode ?? 'replace') !== 'separate'}
                  value={draft.paths.output_dir ?? ''}
                  onChange={(output_dir) => update({ paths: { ...draft.paths, output_dir } })}
                />
                {/* U10: the track title is not a setting. Nothing to configure. */}
                <p className="text-xs text-zinc-500">
                  The new track is named after its language (Polish, French …) and tagged{' '}
                  <code className="font-mono text-zinc-400">pol</code>,{' '}
                  <code className="font-mono text-zinc-400">fre</code> … in the container.
                </p>
              </>
            )}
          </Section>
        )

      case 'audio.options':
        return (
          <Section<AudioOptions>
            sectionKey="audio.options"
            value={(data['audio.options'] as AudioOptions) ?? DEFAULTS['audio.options']}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <TranscodeRulesEditor value={draft} onChange={(next) => update(next)} />
            )}
          </Section>
        )

      case 'target.tag_filter':
        return (
          <Section<TargetTagFilter>
            sectionKey="target.tag_filter"
            value={(data['target.tag_filter'] as TargetTagFilter) ?? DEFAULTS['target.tag_filter']}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <TagSourceFields
                  filter={draft}
                  onChange={(next) => update(next)}
                />
                <StringListEditor
                  label="Required filename tags"
                  inputLabel="Add required tag"
                  values={draft.required_filename_tags ?? []}
                  onChange={(required_filename_tags) => update({ required_filename_tags })}
                  placeholder={tagListHint(draft.tag_match_mode).placeholder}
                  help={settingsHelp('target.tag_filter', 'required_filename_tags')}
                />
                <StringListEditor
                  label="Excluded filename tags"
                  inputLabel="Add excluded tag"
                  values={draft.excluded_filename_tags ?? []}
                  onChange={(excluded_filename_tags) => update({ excluded_filename_tags })}
                  emptyText="No excluded filename tags — nothing is rejected by this list."
                  help={settingsHelp('target.tag_filter', 'excluded_filename_tags')}
                />
                <div className="grid gap-4 md:grid-cols-2">
                  <Field
                    label="Tag match mode"
                    htmlFor="tag-match-mode"
                    hint={tagListHint(draft.tag_match_mode).note}
                    help={settingsHelp('target.tag_filter', 'tag_match_mode')}
                  >
                    <Select
                      id="tag-match-mode"
                      value={draft.tag_match_mode}
                      onChange={(event) =>
                        update({
                          tag_match_mode: event.target.value as TargetTagFilter['tag_match_mode'],
                        })
                      }
                    >
                      <option value="ANY">ANY — at least one tag</option>
                      <option value="ALL">ALL — every tag</option>
                      <option value="REGEX">REGEX — regular expression</option>
                    </Select>
                  </Field>
                  <div className="space-y-1">
                    <Toggle
                      label="Case sensitive"
                      help={settingsHelp('target.tag_filter', 'tag_case_sensitive')}
                      checked={draft.tag_case_sensitive}
                      onChange={(tag_case_sensitive) => update({ tag_case_sensitive })}
                    />
                  </div>
                </div>
              </>
            )}
          </Section>
        )

      case 'watch.options':
        return (
          /* The process mode is edited on the Donor Queue, not here. The
             draft carries the whole served section, so saving the cadence
             preserves process_mode instead of dropping it. */
          <Section<WatchOptions>
            sectionKey="watch.options"
            value={(data['watch.options'] as WatchOptions) ?? DEFAULTS['watch.options']}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <div className="grid gap-4 md:grid-cols-2">
                <NumberField
                  label="Scan interval"
                  unit="s"
                  min={1}
                  max={3600}
                  hint="1–3600 s."
                  boundsMessage="Scan interval must be between 1 and 3600 seconds."
                  value={draft.scan_interval_sec}
                  onChange={(scan_interval_sec) => update({ scan_interval_sec })}
                  help={settingsHelp('watch.options', 'scan_interval_sec')}
                />
                <NumberField
                  label="Stability check interval"
                  unit="s"
                  min={4}
                  hint="Minimum 4 seconds."
                  boundsMessage="Stability check interval must be at least 4 seconds."
                  value={draft.stability_check_interval_sec}
                  onChange={(stability_check_interval_sec) => update({ stability_check_interval_sec })}
                  help={settingsHelp('watch.options', 'stability_check_interval_sec')}
                />
              </div>
            )}
          </Section>
        )

      case 'arr.radarr':
        return (
          <ArrConnectionSection
            kind="radarr"
            optionsKey="arr.radarr.options"
            optionsValue={radarrOptions}
            onDirtyChange={markSectionDirty}
          />
        )

      case 'arr.sonarr':
        return (
          <ArrConnectionSection
            kind="sonarr"
            optionsKey="arr.sonarr.options"
            optionsValue={sonarrOptions}
            onDirtyChange={markSectionDirty}
          />
        )

      case 'security.options':
        return (
          <Section<SecurityOptions>
            sectionKey="security.options"
            value={securityOptions}
            save={save}
            {...dirtyProps}
          >
            {(draft, update) => (
              <>
                <Toggle
                  label="Allow force tag override"
                  help={settingsHelp('security.options', 'allow_force_tag_override')}
                  checked={draft.allow_force_tag_override}
                  onChange={(allow_force_tag_override) => update({ allow_force_tag_override })}
                />
                <StringListEditor
                  label="Trusted proxies"
                  inputLabel="Add trusted proxy"
                  values={draft.trusted_proxies ?? []}
                  onChange={(trusted_proxies) => update({ trusted_proxies })}
                  placeholder="192.0.2.0/24 or 2001:db8::1"
                  emptyText="No trusted proxies — X-Forwarded-For is ignored."
                  help={settingsHelp('security.options', 'trusted_proxies')}
                />
              </>
            )}
          </Section>
        )

      default: {
        const exhaustive: never = key
        return exhaustive
      }
    }
  }

  const downloadExport = async () => {
    setExporting(true)
    setExportError('')
    try {
      const payload = await api.exportSettings()
      const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' })
      const url = URL.createObjectURL(blob)
      const anchor = document.createElement('a')
      anchor.href = url
      const stamp = (payload.exported_at || 'export').replace(/[:]/g, '-')
      anchor.download = `dubarr-settings-${stamp}.json`
      document.body.appendChild(anchor)
      anchor.click()
      anchor.remove()
      URL.revokeObjectURL(url)
    } catch (err) {
      setExportError(err instanceof Error ? err.message : 'export failed')
    } finally {
      setExporting(false)
    }
  }

  return (
    <div>
      <PageHeader
        title="Settings"
        description="Appliance configuration. Each card saves its own section (read-modify-write, so other sections are untouched)."
        primaryAction={
          <Button variant="secondary" size="sm" onClick={() => void downloadExport()} disabled={exporting}>
            {exporting ? 'Exporting…' : 'Export JSON'}
          </Button>
        }
      />

      {settings.isLoading && <Spinner label="Loading settings" />}
      {settings.error && <Alert>Could not load settings: {settings.error.message}</Alert>}
      {exportError && <Alert>{exportError}</Alert>}
      {watchRestartNotice && (
        <Alert tone="warning">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>
              Restart required to apply watch changes. The watch folder is read at startup; the scan
              interval, stability window and tag filter apply without a restart.
            </span>
            <Button size="sm" variant="ghost" onClick={() => setWatchRestartNotice(false)}>
              Dismiss
            </Button>
          </div>
        </Alert>
      )}

      {data && (
        <div className="space-y-8">
          {SETTINGS_GROUPS.map((group) => (
            <section key={group.key} className="space-y-5">
              <h2
                id={`settings-group-${group.key}`}
                className="sticky top-0 z-10 -mx-2 bg-ink-950/95 px-2 py-2 text-xs font-semibold uppercase tracking-wider text-zinc-400 backdrop-blur"
              >
                {group.title}
              </h2>
              {settingsSectionsInGroup(group.key).map((section) => (
                <Fragment key={section.key}>{renderSettingsCard(section.key)}</Fragment>
              ))}
            </section>
          ))}
        </div>
      )}

      <LanguageTagBackfillDialog open={backfillOpen} onClose={() => setBackfillOpen(false)} />
      <ReferenceCompressionDialog open={compressOpen} onClose={() => setCompressOpen(false)} />

      <UnsavedChangesGuard
        dirty={dirty}
        getChanges={getChanges}
        saveAll={saveAllChanges}
      />
    </div>
  )
}
