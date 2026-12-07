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
  arrDiagnosticsLine,
  arrErrorMessage,
  arrKindLabel,
  maskedArrKeyLabel,
  validateArrBaseUrl,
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
import { settingsSection, settingsSectionId } from '../lib/settings-sections'
import { ArrRoots } from './ArrRoots'
import { NumberField, SectionForm } from './SettingsSection'
import { Alert, Badge, Button, Card, Field, Input, Toggle } from './ui'

const ARR_KINDS: readonly ArrConnectionKind[] = ['radarr', 'sonarr']

/** Default listen port of each product, used only for the URL example. */
const ARR_DEFAULT_PORT: Record<ArrConnectionKind, string> = { radarr: '7878', sonarr: '8989' }

type Notice = { tone: 'success' | 'danger'; text: string; diagnostics?: string | null }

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
  onDirtyChange,
}: {
  kind: ArrConnectionKind
  connection?: ArrConnection
  /** Reports this card's dirty transitions to the panel's aggregate. */
  onDirtyChange?: (dirty: boolean) => void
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
  const [dirty, setDirty] = useState(false)
  const [saveStep, setSaveStep] = useState<'idle' | 'testing' | 'saving'>('idle')
  const lastConnection = useRef(connection)

  // A save/delete refetches the list and hands the card a new object. Adopt the
  // server values unless the operator has unsaved edits in this card.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (lastConnection.current === connection) return
    lastConnection.current = connection
    if (dirty) return
    setBaseUrl(connection?.base_url ?? '')
    setEnabled(connection?.enabled ?? true)
    setApiKey('')
  }, [connection, dirty])
  // oxlint-enable react/set-state-in-effect

  // Typing a base URL, an API key or flipping `enabled` marks the card dirty;
  // a successful save or remove clears it. Report the transition so the panel
  // can aggregate both cards into one page-level flag. The mirror is only safe
  // because the reseed effect above bails while `dirty` is true: a save
  // elsewhere hands this card a new `connection` object but cannot adopt it
  // halfway through an edit, and the only writes to `dirty` are these field
  // handlers and a successful save/remove.
  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])

  const onSave = async () => {
    if (saveStep !== 'idle') return
    setNotice(null)
    const check = validateArrBaseUrl(baseUrl)
    if (!check.ok) {
      setBaseUrlError(check.error)
      return
    }
    setBaseUrlError('')
    if (!connection && apiKey.trim() === '') {
      setNotice({ tone: 'danger', text: 'API key is required when adding a connection.' })
      return
    }
    // Trim once: the skip rule, the draft ping and the PUT all see the same
    // values, so a whitespace-only draft is blank everywhere and is never
    // persisted as a key.
    const draftBaseUrl = baseUrl.trim()
    const draftKey = apiKey.trim()
    const payload: ArrConnectionPayload = { base_url: draftBaseUrl, enabled }
    // A blank field must not overwrite the stored secret; omitting the field
    // leaves the server-side key untouched.
    if (draftKey !== '') payload.api_key = draftKey

    // Save is gated on the draft ping. The test endpoint persists nothing, so a
    // failure here leaves the stored connection byte-identical.
    if (arrSaveNeedsTest(draftBaseUrl, draftKey, connection?.base_url)) {
      const testPayload: ArrConnectionTestPayload = { base_url: draftBaseUrl }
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
        return
      }
    }

    setSaveStep('saving')
    save.mutate(
      { kind, payload },
      {
        onSuccess: () => {
          setSaveStep('idle')
          setDirty(false)
          setApiKey('')
          setNotice({ tone: 'success', text: `Saved ${label} connection.` })
          // The arr may report a different root list now: the roots panel
          // below must not keep showing the previous answer.
          void client.invalidateQueries({ queryKey: queryKeys.libraryRoots })
        },
        onError: (error) => {
          setSaveStep('idle')
          setNotice({ tone: 'danger', text: arrErrorMessage(error) })
        },
      },
    )
  }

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
        setDirty(false)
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
            setDirty(true)
            setBaseUrl(event.target.value)
          }}
        />
      </Field>

      <Field label="API key" help={settingsHelp(`arr.${kind}`, 'api_key')} htmlFor={`arr-${kind}-api-key`}>
        <Input
          id={`arr-${kind}-api-key`}
          type="password"
          autoComplete="off"
          value={apiKey}
          onChange={(event) => {
            setDirty(true)
            setApiKey(event.target.value)
          }}
        />
      </Field>

      <Toggle
        label="Enabled"
        help={settingsHelp(`arr.${kind}`, 'enabled')}
        checked={enabled}
        onChange={(next) => {
          setDirty(true)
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
          {test.isPending ? 'Testing…' : 'Test entered connection'}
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
          disabled={saveStep !== 'idle' || save.isPending}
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
 */
export function ArrConnectionsPanel({
  onDirtyChange,
}: {
  onDirtyChange?: (dirty: boolean) => void
}) {
  const connections = useArrConnections()
  const [dirtyKinds, setDirtyKinds] = useState<ReadonlySet<ArrConnectionKind>>(() => new Set())

  const markDirty = useCallback((kind: ArrConnectionKind, dirty: boolean) => {
    setDirtyKinds((current) => {
      if (current.has(kind) === dirty) return current
      const next = new Set(current)
      if (dirty) next.add(kind)
      else next.delete(kind)
      return next
    })
  }, [])

  // One stable handler per card, so a re-render does not re-report.
  const cardDirtyHandlers = useMemo(
    () =>
      Object.fromEntries(
        ARR_KINDS.map((kind) => [kind, (dirty: boolean) => markDirty(kind, dirty)] as const),
      ) as Record<ArrConnectionKind, (dirty: boolean) => void>,
    [markDirty],
  )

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
      <div className="grid gap-4 lg:grid-cols-2">
        {ARR_KINDS.map((kind) => (
          <ArrConnectionCard
            key={kind}
            kind={kind}
            connection={instances.find((candidate) => candidate.kind === kind)}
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
  onDirtyChange?: (dirty: boolean) => void
}) {
  const { title, description } = settingsSection(`arr.${kind}`)
  const connections = useArrConnections()
  const saveSettings = useSaveSettings()
  const [connectionDirty, setConnectionDirty] = useState(false)
  const [optionsDirty, setOptionsDirty] = useState(false)

  // One unsaved flag per card, OR-ed from its two independently saved sections:
  // saving the connection must not clear a dirty options draft, and saving the
  // options must not clear a dirty connection.
  useEffect(() => {
    onDirtyChange?.(connectionDirty || optionsDirty)
  }, [connectionDirty, optionsDirty, onDirtyChange])

  // The options form saves only its own section through the generic envelope;
  // the connection save below never sends this key.
  const saveOptions = (key: SettingsKey, value: object) =>
    saveSettings.mutateAsync({ [key]: value })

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
          onDirtyChange={setConnectionDirty}
        />
        <ArrRoots kind={kind} />
        <div className="border-t border-ink-800 pt-4">
          <SectionForm
            sectionKey={optionsKey}
            value={optionsValue}
            save={saveOptions}
            saveLabel="Save options"
            onDirtyChange={(_key, dirty) => setOptionsDirty(dirty)}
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
