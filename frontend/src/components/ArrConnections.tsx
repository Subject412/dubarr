import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type {
  ArrConnection,
  ArrConnectionKind,
  ArrConnectionPayload,
  ArrConnectionTestPayload,
  ArrRadarrOptions,
  ArrSonarrOptions,
  SettingsKey,
} from '../lib/api'
import {
  arrConnectionBaseline,
  arrConnectionDiff,
  arrDiagnosticsLine,
  arrErrorMessage,
  arrKindLabel,
  maskedArrKeyLabel,
  validateArrBaseUrl,
  type ArrConnectionBaseline,
  type ArrConnectionDraft,
} from '../lib/arr-connections'
import {
  queryKeys,
  useArrConnections,
  useDeleteArrConnection,
  useSaveArrConnection,
  useSaveSettings,
  useTestArrConnection,
} from '../lib/hooks'
import { settingsHelp } from '../lib/settings-help'
import { settingsSection, settingsSectionId, type SettingsSectionKey } from '../lib/settings-sections'
import type { SettingsChangeReport } from '../lib/settings-diff'
import { ArrRoots } from './ArrRoots'
import { NumberField, SectionForm } from './SettingsSection'
import { Alert, Badge, Button, Card, Field, Input, Toggle } from './ui'

const ARR_KINDS: readonly ArrConnectionKind[] = ['radarr', 'sonarr']

/** Default listen port of each product, used only for the URL example. */
const ARR_DEFAULT_PORT: Record<ArrConnectionKind, string> = { radarr: '7878', sonarr: '8989' }

type Notice = { tone: 'success' | 'danger'; text: string; diagnostics?: string | null }

/**
 * A card's report plus whether it edits a stored connection. Continue uses
 * this to tell a real enabled-only save on an existing connection from the
 * same flip on an unconfigured card, where there is nothing to enable.
 */
type ArrConnectionReport = SettingsChangeReport & { hasStoredConnection: boolean }

/**
 * Whether Save must ping the draft before persisting it. Stored secrets are
 * never read or compared: a blank key field with an unchanged base URL means
 * the server reuses the saved key (so flipping `enabled` while the arr is down
 * still persists). A changed base URL, or any key in the field, is tested.
 * Both arguments are already trimmed by the caller.
 */
function arrSaveNeedsTest(baseUrl: string, apiKey: string, storedBaseUrl?: string): boolean {
  return !(apiKey === '' && baseUrl === (storedBaseUrl ?? '').trim())
}

/**
 * One Radarr or Sonarr connection. The API key field is write-only: it starts
 * empty on every mount, is cleared after a save, and the stored key is only
 * ever displayed as the server's mask. Leaving it blank keeps the saved key.
 */
function ArrConnectionCard({
  kind,
  connection,
  savingDrafts = false,
  onDirtyChange,
}: {
  kind: ArrConnectionKind
  connection?: ArrConnection
  /**
   * True while the panel's aggregate Continue save is running; the card's own
   * Save must not start a second write.
   */
  savingDrafts?: boolean
  /**
   * Reports this card's diff and a save that rejects on failure, so Save and
   * leave can run the same validate → draft test → PUT sequence as the button.
   */
  onDirtyChange?: (dirty: boolean, report: ArrConnectionReport) => void
}) {
  const label = arrKindLabel(kind)
  const port = ARR_DEFAULT_PORT[kind]
  const save = useSaveArrConnection()
  const remove = useDeleteArrConnection()
  const test = useTestArrConnection()
  const client = useQueryClient()

  const [baseUrl, setBaseUrl] = useState(connection?.base_url ?? '')
  const [apiKey, setApiKey] = useState('')
  const [enabled, setEnabled] = useState(connection?.enabled ?? true)
  const [baseUrlError, setBaseUrlError] = useState('')
  const [notice, setNotice] = useState<Notice | null>(null)
  const [saveStep, setSaveStep] = useState<'idle' | 'testing' | 'saving'>('idle')
  const lastConnection = useRef(connection)
  // What the draft is measured against. Seeded from the server and moved
  // forward after a save/remove, so the dialog clears immediately rather than
  // waiting for the list refetch.
  const [baseline, setBaseline] = useState<ArrConnectionBaseline>(() =>
    arrConnectionBaseline(connection),
  )

  // The draft meant for saving and reporting, read from a ref so the stable
  // `performSave` always sees the latest keystrokes.
  const draftRef = useRef<ArrConnectionDraft>({ base_url: baseUrl, enabled, api_key: apiKey })
  useEffect(() => {
    draftRef.current = { base_url: baseUrl, enabled, api_key: apiKey }
  }, [baseUrl, enabled, apiKey])

  const diff = useMemo(
    () => arrConnectionDiff(baseline, { base_url: baseUrl, enabled, api_key: apiKey }),
    [baseline, baseUrl, enabled, apiKey],
  )
  // Derived, not a flag: a reverted edit is clean again, exactly like the
  // section forms.
  const dirty = diff.length > 0

  // A save/delete refetches the list and hands the card a new object. Adopt the
  // server values unless the operator has unsaved edits in this card.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (lastConnection.current === connection) return
    lastConnection.current = connection
    if (dirty) return
    const next = arrConnectionBaseline(connection)
    setBaseline(next)
    setBaseUrl(next.base_url)
    setEnabled(next.enabled)
    setApiKey('')
  }, [connection, dirty])
  // oxlint-enable react/set-state-in-effect

  // Mutations and props live in a ref so `performSave` stays stable while the
  // dialog holds it; the save it hands over must be the latest one.
  const propsRef = useRef({ kind, label, connection, test, save, client })
  useEffect(() => {
    propsRef.current = { kind, label, connection, test, save, client }
  })

  /**
   * Validate, ping the draft when it changed, then persist — the card's whole
   * Save. Rejects on any failure so Save and leave stops and names the product;
   * the Save button swallows that rejection because the notice is already set.
   */
  const performSave = useCallback(async () => {
    const { kind, label, connection, test, save, client } = propsRef.current
    const { base_url: draftBaseUrl, enabled, api_key: draftApiKey } = draftRef.current
    setNotice(null)
    const check = validateArrBaseUrl(draftBaseUrl)
    if (!check.ok) {
      setBaseUrlError(check.error)
      throw new Error(check.error)
    }
    setBaseUrlError('')
    if (!connection && draftApiKey.trim() === '') {
      const text = 'API key is required when adding a connection.'
      setNotice({ tone: 'danger', text })
      throw new Error(text)
    }
    // Trim once: the skip rule, the draft ping and the PUT all see the same
    // values, so a whitespace-only draft is blank everywhere and is never
    // persisted as a key.
    const trimmedBaseUrl = draftBaseUrl.trim()
    const draftKey = draftApiKey.trim()
    const payload: ArrConnectionPayload = { base_url: trimmedBaseUrl, enabled }
    // A blank field must not overwrite the stored secret; omitting the field
    // leaves the server-side key untouched.
    if (draftKey !== '') payload.api_key = draftKey

    // Save is gated on the draft ping. The test endpoint persists nothing, so a
    // failure here leaves the stored connection byte-identical.
    if (arrSaveNeedsTest(trimmedBaseUrl, draftKey, connection?.base_url)) {
      const testPayload: ArrConnectionTestPayload = { base_url: trimmedBaseUrl }
      if (draftKey !== '') testPayload.api_key = draftKey
      setSaveStep('testing')
      try {
        await test.mutateAsync({ kind, payload: testPayload })
      } catch (error) {
        setSaveStep('idle')
        setNotice({
          tone: 'danger',
          text: arrErrorMessage(error),
          diagnostics: arrDiagnosticsLine(error),
        })
        throw new Error(arrErrorMessage(error))
      }
    }

    setSaveStep('saving')
    // What this save wrote. The server stores the trimmed URL (`arr.go`), so
    // the draft is reconciled with its answer below — unless the operator typed
    // again while the PUT was in flight.
    const sent = { base_url: trimmedBaseUrl, enabled, api_key: draftKey }
    try {
      const updated = await save.mutateAsync({ kind, payload })
      setBaseline(arrConnectionBaseline(updated))
      const latest = draftRef.current
      if (
        latest.base_url.trim() === sent.base_url &&
        latest.enabled === sent.enabled &&
        latest.api_key.trim() === sent.api_key
      ) {
        // Adopt the server's normalisation; measuring the draft against the
        // stored value would otherwise leave a phantom diff and re-open the
        // guard after a successful save.
        setBaseUrl((updated.base_url ?? sent.base_url).trim())
        setEnabled(updated.enabled ?? sent.enabled)
      }
    } catch (error) {
      setSaveStep('idle')
      setNotice({ tone: 'danger', text: arrErrorMessage(error) })
      throw new Error(arrErrorMessage(error))
    }
    setSaveStep('idle')
    setApiKey('')
    setNotice({ tone: 'success', text: `Saved ${label} connection.` })
    // The arr may report a different root list now: the roots panel below must
    // not keep showing the previous answer.
    void client.invalidateQueries({ queryKey: queryKeys.libraryRoots })
  }, [])

  const onSave = () => {
    if (savingDrafts || saveStep !== 'idle') return
    // The button renders the failure itself; only Save and leave needs the
    // rejection to stop the loop.
    void performSave().catch(() => {})
  }

  // Report on every draft change — including the one that turns clean again —
  // so the page can aggregate this connection with its options form.
  useEffect(() => {
    onDirtyChange?.(dirty, {
      key: `arr.${kind}`,
      diff,
      save: performSave,
      hasStoredConnection: connection !== undefined,
    })
  }, [connection, dirty, diff, kind, onDirtyChange, performSave])

  const onTest = () => {
    setNotice(null)
    const check = validateArrBaseUrl(baseUrl)
    if (!check.ok) {
      setBaseUrlError(check.error)
      return
    }
    setBaseUrlError('')
    // Test the draft, not the saved config: the form values are sent as the
    // ping target and the server persists none of them. A blank (or
    // whitespace-only) key field omits `api_key`, which tells the server to use
    // the stored key.
    const payload: ArrConnectionTestPayload = { base_url: baseUrl.trim() }
    if (apiKey.trim() !== '') payload.api_key = apiKey
    test.mutate(
      { kind, payload },
      {
        onSuccess: () =>
          setNotice({ tone: 'success', text: `${label} accepted the entered connection.` }),
        // A failed ping carries server-classified diagnostics (class/status/
        // host) alongside the generic error; show both, and never the key.
        onError: (error) =>
          setNotice({
            tone: 'danger',
            text: arrErrorMessage(error),
            diagnostics: arrDiagnosticsLine(error),
          }),
      },
    )
  }

  const onRemove = () => {
    setNotice(null)
    remove.mutate(kind, {
      onSuccess: () => {
        setBaseline(arrConnectionBaseline(undefined))
        setBaseUrl('')
        setApiKey('')
        setEnabled(true)
        setNotice({ tone: 'success', text: `Removed ${label} connection.` })
        void client.invalidateQueries({ queryKey: queryKeys.libraryRoots })
      },
      onError: (error) => setNotice({ tone: 'danger', text: arrErrorMessage(error) }),
    })
  }

  return (
    <div
      role="group"
      aria-label={`${label} connection`}
      className="space-y-3 rounded-lg border border-ink-800 bg-ink-950/40 p-4"
    >
      <div className="flex items-center justify-between gap-3">
        <h3 className="text-sm font-semibold text-zinc-100">{label}</h3>
        {connection ? (
          <Badge tone={connection.enabled ? 'success' : 'neutral'}>
            {connection.enabled ? 'enabled' : 'disabled'}
          </Badge>
        ) : (
          <Badge tone="neutral">not configured</Badge>
        )}
      </div>

      <p className="text-xs text-zinc-500">
        {connection && connection.api_key !== '' ? (
          <>
            Stored API key: <code className="text-zinc-300">{maskedArrKeyLabel(connection.api_key)}</code>
            {' · '}leave the field blank to keep it.
          </>
        ) : (
          'No API key saved yet.'
        )}
      </p>

      <Field
        label="Base URL"
        hint={`Include the scheme, e.g. http://192.168.1.10:${port}.`}
        error={baseUrlError}
        help={settingsHelp(`arr.${kind}`, 'base_url')}
        htmlFor={`arr-${kind}-base-url`}
      >
        <Input
          id={`arr-${kind}-base-url`}
          type="text"
          spellCheck={false}
          placeholder={`http://${kind}.local:${port}`}
          value={baseUrl}
          onChange={(event) => {
            setBaseUrl(event.target.value)
          }}
        />
      </Field>

      <Field label="API Key" help={settingsHelp(`arr.${kind}`, 'api_key')} htmlFor={`arr-${kind}-api-key`}>
        <Input
          id={`arr-${kind}-api-key`}
          type="password"
          autoComplete="off"
          value={apiKey}
          onChange={(event) => {
            setApiKey(event.target.value)
          }}
        />
      </Field>

      <Toggle
        label="Enabled"
        help={settingsHelp(`arr.${kind}`, 'enabled')}
        checked={enabled}
        onChange={(next) => {
          setEnabled(next)
        }}
      />

      {notice && (
        <Alert tone={notice.tone}>
          {notice.text}
          {notice.diagnostics && (
            <span className="mt-1 block text-xs opacity-80">{notice.diagnostics}</span>
          )}
        </Alert>
      )}

      <p className="text-right text-xs text-zinc-500">
        Testing checks the values above without saving; Save tests first, then stores.
      </p>

      <div className="flex flex-wrap justify-end gap-2">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          onClick={onTest}
          disabled={test.isPending || saveStep !== 'idle' || baseUrl.trim() === ''}
        >
          {test.isPending ? 'Testing…' : 'Test'}
        </Button>
        {connection && (
          <Button
            type="button"
            variant="danger"
            size="sm"
            onClick={onRemove}
            disabled={remove.isPending || saveStep !== 'idle'}
          >
            {remove.isPending ? 'Removing…' : 'Remove connection'}
          </Button>
        )}
        <Button
          type="button"
          variant="secondary"
          size="sm"
          onClick={onSave}
          disabled={savingDrafts || saveStep !== 'idle' || save.isPending}
        >
          {saveStep === 'testing' ? 'Testing…' : saveStep === 'saving' ? 'Saving…' : 'Save'}
        </Button>
      </div>
    </div>
  )
}

/**
 * Both connection cards plus the list query. The two cards share one cached
 * query, so a save in either refreshes both masks. Each card reports its own
 * dirty state; the panel reports `count > 0`, so saving one card cannot clear
 * the other's flag.
 *
 * Setup's Continue needs more than that boolean: it must submit the drafts the
 * operator typed, through each card's own validate → test → PUT path. The panel
 * keeps the latest report per kind and exposes one aggregate action.
 */
export function ArrConnectionsPanel({
  onDirtyChange,
  onSaveDraftsReady,
}: {
  onDirtyChange?: (dirty: boolean) => void
  /** Registers step 3’s Continue: save every card that holds typed credentials. */
  onSaveDraftsReady?: (saveDrafts: () => Promise<void>, stopSaving: () => void) => void
}) {
  const connections = useArrConnections()
  const [dirtyKinds, setDirtyKinds] = useState<ReadonlySet<ArrConnectionKind>>(() => new Set())
  // True while Continue's aggregate save is running, so neither card can start
  // a second write from its own Save button.
  const [savingDrafts, setSavingDrafts] = useState(false)
  // The card's latest diff and save, kept so Continue can read it at click time
  // rather than at render time.
  const reportsRef = useRef(new Map<ArrConnectionKind, ArrConnectionReport>())

  // Whether Continue may still start the next product. The panel is mounted
  // only while step 3 is on screen, so unmounting it — including through the
  // wizard's 'Set up later' exit — is the operator leaving. A save already in
  // flight is allowed to land; this only withholds the cards after it.
  const liveRef = useRef(true)
  const stopSaving = useCallback(() => {
    liveRef.current = false
  }, [])

  useEffect(() => {
    liveRef.current = true
    return () => {
      liveRef.current = false
    }
  }, [])

  const markDirty = useCallback((kind: ArrConnectionKind, dirty: boolean) => {
    setDirtyKinds((current) => {
      if (current.has(kind) === dirty) return current
      const next = new Set(current)
      if (dirty) next.add(kind)
      else next.delete(kind)
      return next
    })
  }, [])

  const reportCard = useCallback(
    (kind: ArrConnectionKind, dirty: boolean, report: ArrConnectionReport) => {
      // A clean card has nothing to save; deleting the report is what makes a
      // saved card unreachable for the rest of this Continue pass.
      if (dirty) reportsRef.current.set(kind, report)
      else reportsRef.current.delete(kind)
      markDirty(kind, dirty)
    },
    [markDirty],
  )

  // One stable handler per card, so a re-render does not re-report.
  const cardDirtyHandlers = useMemo(
    () =>
      Object.fromEntries(
        ARR_KINDS.map(
          (kind) =>
            [
              kind,
              (dirty: boolean, report: ArrConnectionReport) => reportCard(kind, dirty, report),
            ] as const,
        ),
      ) as Record<
        ArrConnectionKind,
        (dirty: boolean, report: ArrConnectionReport) => void
      >,
    [reportCard],
  )

  /**
   * Continue's save: every card holding a typed credential, in fixed product
   * order. A report is skipped when it has no `base_url` row, no `api_key` row,
   * and either no `enabled` row or no stored connection: an empty or
   * whitespace-only card and an `enabled`-only flip on an unconfigured card are
   * not connections to add. An enabled flip on a stored connection is a save.
   * The card's rejection is rethrown unchanged: it has already rendered the
   * offending field or failure, and Continue stops there.
   * Between products the loop checks `liveRef`: once the operator has left the
   * step no further card is tested or saved.
   */
  const saveDrafts = useCallback(async () => {
    setSavingDrafts(true)
    try {
      for (const kind of ARR_KINDS) {
        if (!liveRef.current) return
        const report = reportsRef.current.get(kind)
        if (!report) continue
        const typed = report.diff.some(
          (row) => row.path === 'base_url' || row.path === 'api_key',
        )
        const enabledOnly = report.diff.some((row) => row.path === 'enabled')
        if (!typed && !(enabledOnly && report.hasStoredConnection)) continue
        await report.save()
      }
    } finally {
      setSavingDrafts(false)
    }
  }, [])

  useEffect(() => {
    onSaveDraftsReady?.(saveDrafts, stopSaving)
  }, [onSaveDraftsReady, saveDrafts, stopSaving])

  useEffect(() => {
    onDirtyChange?.(dirtyKinds.size > 0)
  }, [dirtyKinds, onDirtyChange])

  // Be tolerant of a proxy/mocked body without `instances`. The cards render
  // while the list is still in flight so their fields and help are available
  // immediately; a freshly fetched connection is adopted once it arrives.
  const instances = Array.isArray(connections.data?.instances) ? connections.data.instances : []

  return (
    <div className="space-y-4">
      {connections.error && <Alert>{arrErrorMessage(connections.error)}</Alert>}
      <div className="grid gap-4" data-testid="arr-connections-grid">
        {ARR_KINDS.map((kind) => (
          <ArrConnectionCard
            key={kind}
            kind={kind}
            connection={instances.find((candidate) => candidate.kind === kind)}
            savingDrafts={savingDrafts}
            onDirtyChange={cardDirtyHandlers[kind]}
          />
        ))}
      </div>
    </div>
  )
}

/**
 * One kind's Settings card: the connection form, the root folders the arr
 * reports, and — below them — that product's options section
 * (`arr.radarr.options` / `arr.sonarr.options`). The two forms save
 * independently: the connection through the masked arr endpoint, the options
 * through the generic settings envelope, so neither write can carry the
 * other's key.
 */
export function ArrConnectionSection({
  kind,
  optionsKey,
  optionsValue,
  onDirtyChange,
}: {
  kind: ArrConnectionKind
  /** The product's own options section; the retired shared key never appears. */
  optionsKey: 'arr.radarr.options' | 'arr.sonarr.options'
  /** Its served value, already merged with the shipped defaults. */
  optionsValue: ArrRadarrOptions | ArrSonarrOptions
  /**
   * Both forms report independently, keyed by their own section
   * (`arr.radarr` / `arr.radarr.options`), so saving one cannot clear the
   * other's dirty flag.
   */
  onDirtyChange?: (key: SettingsSectionKey, dirty: boolean, report?: SettingsChangeReport) => void
}) {
  const { title, description } = settingsSection(`arr.${kind}`)
  const connections = useArrConnections()
  const saveSettings = useSaveSettings()

  // The options form saves only its own section through the generic envelope;
  // the connection save below never sends this key.
  const saveOptions = (key: SettingsKey, value: object) =>
    saveSettings.mutateAsync({ [key]: value })

  // One stable handler, so the card does not re-report on every parent render.
  const reportConnection = useCallback(
    (dirty: boolean, report: SettingsChangeReport) =>
      onDirtyChange?.(report.key, dirty, report),
    [onDirtyChange],
  )

  // Be tolerant of a proxy/mocked body without `instances`, as the panel is.
  const instances = Array.isArray(connections.data?.instances) ? connections.data.instances : []
  const radarr = kind === 'radarr'
  const hideField = radarr ? 'hide_unmonitored_movies' : 'hide_unmonitored_episodes'
  const hideLabel = radarr ? 'Hide unmonitored movies' : 'Hide unmonitored episodes'

  return (
    <Card
      id={settingsSectionId(`arr.${kind}`)}
      title={title}
      description={description}
      scrollMarginClassName="scroll-mt-16"
    >
      <div className="space-y-4">
        {connections.error && <Alert>{arrErrorMessage(connections.error)}</Alert>}
        <ArrConnectionCard
          kind={kind}
          connection={instances.find((candidate) => candidate.kind === kind)}
          onDirtyChange={reportConnection}
        />
        <ArrRoots kind={kind} />
        <div className="space-y-4 border-t border-ink-800 pt-4">
          <h4 className="text-sm font-semibold text-zinc-100">Polling &amp; visibility</h4>
          <SectionForm
            sectionKey={optionsKey}
            value={optionsValue}
            save={saveOptions}
            saveLabel="Save options"
            onDirtyChange={onDirtyChange}
          >
            {(draft, update) => (
              <>
                <NumberField
                  label="Poll interval (s)"
                  value={draft.poll_interval_sec}
                  onChange={(poll_interval_sec) => update({ poll_interval_sec })}
                  min={30}
                  max={86400}
                  boundsMessage="Poll interval must be between 30 and 86400 seconds."
                  help={settingsHelp(optionsKey, 'poll_interval_sec')}
                />
                <Toggle
                  label={hideLabel}
                  help={settingsHelp(optionsKey, hideField)}
                  checked={
                    radarr
                      ? (draft as ArrRadarrOptions).hide_unmonitored_movies
                      : (draft as ArrSonarrOptions).hide_unmonitored_episodes
                  }
                  onChange={(next) =>
                    radarr
                      ? update({ hide_unmonitored_movies: next })
                      : update({ hide_unmonitored_episodes: next })
                  }
                />
              </>
            )}
          </SectionForm>
        </div>
      </div>
    </Card>
  )
}
