import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, Navigate, useNavigate } from 'react-router-dom'
import { ApiError, api, type LanguagesPolicy, type StoragePaths, type TargetTagFilter } from '../lib/api'
import { currentStoragePaths, DEFAULT_SETTINGS, withLanguageGroups } from '../lib/defaults'
import { useAuthStatus, useSaveSettings, useSettings, useSetup } from '../lib/hooks'
import { ORIGINAL_TOKEN_PRESETS, REFERENCE_TOKEN_PRESETS } from '../lib/language-presets'
import { ArrConnectionsPanel } from '../components/ArrConnections'
import { PathField } from '../components/PathPicker'
import { cn } from '../lib/cn'
import { settingsHelp } from '../lib/settings-help'
import { tagListHint } from '../lib/tag-filter-hint'
import {
  Alert,
  Button,
  Field,
  Input,
  Select,
  StringListEditor,
  Toggle,
} from '../components/ui'

const STEPS = ['Administrator', 'Storage', 'Languages & tags', '*arr connections', 'Finish'] as const

export function SetupPage() {
  const navigate = useNavigate()
  const status = useAuthStatus()
  const setup = useSetup()
  const saveSettings = useSaveSettings()
  const [step, setStep] = useState(0)

  // Step 3's Continue. The panel registers the aggregate save once it mounts;
  // the wizard never reaches into a card itself.
  const arrSaveDrafts = useRef<(() => Promise<void>) | null>(null)
  const arrStopSaving = useRef<(() => void) | null>(null)
  const registerArrSave = useCallback((save: () => Promise<void>, stopSaving: () => void) => {
    arrSaveDrafts.current = save
    arrStopSaving.current = stopSaving
  }, [])
  const [arrSaving, setArrSaving] = useState(false)

  const settings = useSettings(step >= 1)

  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  // Server and 409 failures share the top alert; client validation belongs to
  // the field that failed, so each message sits under its own input.
  const [adminError, setAdminError] = useState('')
  const [adminFieldErrors, setAdminFieldErrors] = useState({
    username: '',
    password: '',
    confirm: '',
  })

  const [storage, setStorage] = useState<StoragePaths>(DEFAULT_SETTINGS['storage.paths'])
  const [storageError, setStorageError] = useState('')

  const [languages, setLanguages] = useState<LanguagesPolicy>(DEFAULT_SETTINGS['languages.policy'])
  const [tagFilter, setTagFilter] = useState<TargetTagFilter>(DEFAULT_SETTINGS['target.tag_filter'])
  const [languageError, setLanguageError] = useState('')

  const [adminCreated, setAdminCreated] = useState(false)
  const [requiresLogin, setRequiresLogin] = useState(false)

  // Adopt anything already persisted (e.g. reseeding work_dir from the server).
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    const data = settings.data?.settings
    if (!data) return
    // A payload from an older build may still carry the retired `media_roots`;
    // adopting it would echo it back on save, which the server rejects.
    if (data['storage.paths']) setStorage(currentStoragePaths(data['storage.paths']))
    if (data['languages.policy']) setLanguages(withLanguageGroups(data['languages.policy']))
    if (data['target.tag_filter']) setTagFilter(data['target.tag_filter'])
  }, [settings.data])
  // oxlint-enable react/set-state-in-effect

  // An already-initialised, signed-in visitor does not belong in the wizard.
  // `adminCreated` is set synchronously right after a successful setup mutation,
  // before any further awaits, so the auth-status refetch that the mutation
  // invalidates cannot commit while this guard still believes the wizard is unowned.
  if (!adminCreated && status.data?.initialized && status.data.authenticated) {
    return <Navigate to="/library" replace />
  }

  // Parts of the install the operator would still be missing if they left now.
  // Purely derived from local state: this drives the warning text only.
  const unsetParts: string[] = []
  if (storage.watch_dir.trim() === '') unsetParts.push('watch folder')
  if (storage.vault_dir.trim() === '') unsetParts.push('vault folder')

  const skipSetup = () => {
    // Stop the arr step's draft loop before leaving, so no further product is
    // tested or saved. A save already in flight may still land; the wizard
    // itself writes nothing here and leaves each section to Settings.
    arrStopSaving.current?.()
    navigate('/library', { replace: true })
  }

  const saveStep = async (key: string, value: object) => {
    await saveSettings.mutateAsync({ [key]: value })
  }

  const clearAdminFieldError = (field: keyof typeof adminFieldErrors) => {
    setAdminFieldErrors((current) =>
      current[field] === '' ? current : { ...current, [field]: '' },
    )
  }

  const submitAdmin = async (event: FormEvent) => {
    event.preventDefault()
    setAdminError('')
    // Every submit starts from a clean slate, so a fixed field cannot keep an
    // error from the previous attempt.
    setAdminFieldErrors({ username: '', password: '', confirm: '' })
    if (username.trim() === '') {
      setAdminFieldErrors((current) => ({ ...current, username: 'Username is required.' }))
      return
    }
    if (password.length < 8) {
      setAdminFieldErrors((current) => ({
        ...current,
        password: 'Password must be at least 8 characters.',
      }))
      return
    }
    if (password !== confirm) {
      setAdminFieldErrors((current) => ({ ...current, confirm: 'Passwords do not match.' }))
      return
    }
    try {
      await setup.mutateAsync({ username: username.trim(), password })
      // Claim the wizard before any further await: the mutation invalidates the
      // auth-status query, and that refetch is delivered on a later macrotask.
      // If it landed while `adminCreated` was still false the guard above would
      // redirect to /library and unmount this wizard mid-flow.
      setAdminCreated(true)
      // /api/auth/setup sets the session cookie itself; fall back to login if a
      // deployment ever returns 201 without a session. This is best effort and
      // must never strand the wizard: the account already exists server-side.
      try {
        const probe = await api.authStatus()
        if (!probe.authenticated) await api.login(username.trim(), password)
      } catch {
        // /api/auth/setup sets the session cookie itself. If this best-effort
        // probe fails the account still exists; continue the wizard rather than
        // stranding the operator on a form that can no longer be submitted.
      }
      setStep(1)
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        setRequiresLogin(true)
        setAdminError('Setup already completed on this appliance. Sign in with the existing account.')
        return
      }
      setAdminError(error instanceof Error ? error.message : 'Could not create the administrator.')
    }
  }

  const submitStorage = async (event: FormEvent) => {
    event.preventDefault()
    setStorageError('')
    const missing = [storage.watch_dir, storage.vault_dir].find((path) => path.trim() === '')
    if (missing !== undefined) {
      setStorageError('Watch folder and vault folder are required.')
      return
    }
    const invalid = [storage.watch_dir, storage.vault_dir, storage.work_dir]
      .filter((path) => path.trim() !== '')
      .find((path) => !path.startsWith('/'))
    if (invalid !== undefined) {
      setStorageError(`Path "${invalid}" must be absolute.`)
      return
    }
    try {
      await saveStep('storage.paths', currentStoragePaths(storage))
      setStep(2)
    } catch (error) {
      setStorageError(error instanceof Error ? error.message : 'Could not save storage paths.')
    }
  }

  const continueFromArr = async () => {
    if (arrSaving) return
    setArrSaving(true)
    try {
      // Resolves immediately when nothing was typed; a real save rejection is
      // already rendered on the offending card.
      await arrSaveDrafts.current?.()
      // Advance only from the step the save started on: a late resolution must
      // not move a step the operator already left.
      setStep((current) => (current === 3 ? 4 : current))
    } catch {
      // Stay on step 3; the card names the field or the failure.
    } finally {
      setArrSaving(false)
    }
  }

  const submitLanguages = async (event: FormEvent) => {
    event.preventDefault()
    setLanguageError('')
    if (languages.donor_languages.length === 0) {
      setLanguageError('Add at least one donor language.')
      return
    }
    try {
      await saveSettings.mutateAsync({
        'languages.policy': languages,
        'target.tag_filter': tagFilter,
      })
      setStep(3)
    } catch (error) {
      setLanguageError(error instanceof Error ? error.message : 'Could not save language policy.')
    }
  }

  return (
    <div className="min-h-full bg-ink-950 px-4 py-10 sm:py-16">
      <div className="mx-auto w-full max-w-3xl">
        <header className="mb-8 flex items-center gap-3">
          <img
            src="/icon-512.png"
            alt=""
            aria-hidden="true"
            className="h-12 w-12 object-contain"
          />
          <div>
            <h1 className="text-xl font-semibold tracking-tight text-zinc-100">Dubarr first-run setup</h1>
            <p className="text-sm text-zinc-500">Configure the appliance before your first library scan.</p>
          </div>
        </header>

        <ol className="mb-6 flex flex-wrap gap-2" aria-label="Setup progress">
          {STEPS.map((name, index) => (
            <li key={name} className="flex items-center gap-2">
              <span
                className={cn(
                  'grid h-6 w-6 place-items-center rounded-full border text-xs font-semibold',
                  index < step && 'border-accent-500 bg-accent-500 text-ink-950',
                  index === step && 'border-accent-500 text-accent-400',
                  index > step && 'border-ink-600 text-zinc-500',
                )}
                aria-current={index === step ? 'step' : undefined}
              >
                {index < step ? '✓' : index + 1}
              </span>
              <span
                className={cn(
                  'text-xs',
                  index === step ? 'text-zinc-100' : 'text-zinc-500',
                  index > step && 'hidden sm:inline',
                )}
              >
                {name}
              </span>
            </li>
          ))}
        </ol>

        <div className="rounded-xl border border-ink-800 bg-ink-900 p-6 shadow-xl">
          {step === 0 && (
            <form onSubmit={(event) => void submitAdmin(event)} className="space-y-5" noValidate>
              <div>
                <h2 className="text-lg font-semibold text-zinc-100">Administrator account</h2>
                <p className="text-sm text-zinc-400">
                  This account owns the appliance. Password must be at least 8 characters.
                </p>
              </div>
              {adminError && <Alert>{adminError}</Alert>}
              {requiresLogin && (
                <p className="text-sm text-zinc-400">
                  <Link className="text-accent-400 underline" to="/login">
                    Go to sign in
                  </Link>
                </p>
              )}
              <Field label="Username" htmlFor="setup-username" error={adminFieldErrors.username}>
                <Input
                  id="setup-username"
                  autoComplete="username"
                  value={username}
                  onChange={(event) => {
                    setUsername(event.target.value)
                    clearAdminFieldError('username')
                  }}
                />
              </Field>
              <Field
                label="Password"
                hint="Minimum 8 characters."
                htmlFor="setup-password"
                error={adminFieldErrors.password}
              >
                <Input
                  id="setup-password"
                  type="password"
                  autoComplete="new-password"
                  value={password}
                  onChange={(event) => {
                    setPassword(event.target.value)
                    clearAdminFieldError('password')
                  }}
                />
              </Field>
              <Field label="Confirm password" htmlFor="setup-confirm" error={adminFieldErrors.confirm}>
                <Input
                  id="setup-confirm"
                  type="password"
                  autoComplete="new-password"
                  value={confirm}
                  onChange={(event) => {
                    setConfirm(event.target.value)
                    clearAdminFieldError('confirm')
                  }}
                />
              </Field>
              <div className="flex justify-end">
                <Button type="submit" disabled={setup.isPending}>
                  {setup.isPending ? 'Creating…' : 'Create administrator'}
                </Button>
              </div>
            </form>
          )}

          {step === 1 && (
            <form onSubmit={(event) => void submitStorage(event)} className="space-y-5">
              <div>
                <h2 className="text-lg font-semibold text-zinc-100">Storage paths</h2>
                <p className="text-sm text-zinc-400">
                  Absolute paths the appliance watches, protects and works in.
                </p>
              </div>
              {storageError && <Alert>{storageError}</Alert>}
              <div className="grid gap-4 md:grid-cols-2">
                <PathField
                  label="Watch folder"
                  hint="Incoming donor media."
                  value={storage.watch_dir}
                  onChange={(watch_dir) => setStorage({ ...storage, watch_dir })}
                />
                <PathField
                  label="Audio Vault"
                  hint="The Audio Vault: the library dubarr owns — a read-only source of original tracks."
                  value={storage.vault_dir}
                  onChange={(vault_dir) => setStorage({ ...storage, vault_dir })}
                />
                <PathField
                  label="Temp folder"
                  hint="Temporary scratch space — files live here only while a job runs, then it is cleared."
                  value={storage.work_dir}
                  onChange={(work_dir) => setStorage({ ...storage, work_dir })}
                />
              </div>
              <div className="flex justify-between">
                <Button type="button" variant="ghost" onClick={() => setStep(0)}>
                  Back
                </Button>
                <Button type="submit" disabled={saveSettings.isPending}>
                  {saveSettings.isPending ? 'Saving…' : 'Save & continue'}
                </Button>
              </div>
            </form>
          )}

          {step === 2 && (
            <form onSubmit={(event) => void submitLanguages(event)} className="space-y-5">
              <div>
                <h2 className="text-lg font-semibold text-zinc-100">Languages &amp; tags</h2>
                <p className="text-sm text-zinc-400">
                  Which languages Dubarr may take from a donor, which it adds to a Target when
                  missing, and which may time-align — plus which files the processing filter accepts.
                </p>
              </div>
              {languageError && <Alert>{languageError}</Alert>}
              <StringListEditor
                label="Donor languages"
                inputLabel="Add donor language"
                values={languages.donor_languages}
                onChange={(donor_languages) => setLanguages({ ...languages, donor_languages })}
                placeholder="pol"
                help={settingsHelp('languages.policy', 'donor_languages')}
                presets={ORIGINAL_TOKEN_PRESETS}
              />
              <StringListEditor
                label="Target languages"
                inputLabel="Add target language"
                values={languages.target_languages}
                onChange={(target_languages) => setLanguages({ ...languages, target_languages })}
                placeholder="pol"
                help={settingsHelp('languages.policy', 'target_languages')}
                presets={ORIGINAL_TOKEN_PRESETS}
              />
              <StringListEditor
                label="Reference languages"
                inputLabel="Add reference language"
                values={languages.reference_languages}
                onChange={(reference_languages) =>
                  setLanguages({ ...languages, reference_languages })
                }
                placeholder="eng"
                help={settingsHelp('languages.policy', 'reference_languages')}
                presets={REFERENCE_TOKEN_PRESETS}
              />
              <div className="border-t border-ink-800 pt-4">
                <StringListEditor
                  label="Required filename tags"
                  inputLabel="Add required tag"
                  values={tagFilter.required_filename_tags}
                  onChange={(required_filename_tags) => setTagFilter({ ...tagFilter, required_filename_tags })}
                  placeholder={tagListHint(tagFilter.tag_match_mode).placeholder}
                  help={settingsHelp('target.tag_filter', 'required_filename_tags')}
                />
              </div>
              <div className="grid gap-4 md:grid-cols-2">
                <Field
                  label="Tag match mode"
                  htmlFor="setup-tag-mode"
                  hint={tagListHint(tagFilter.tag_match_mode).note}
                  help={settingsHelp('target.tag_filter', 'tag_match_mode')}
                >
                  <Select
                    id="setup-tag-mode"
                    value={tagFilter.tag_match_mode}
                    onChange={(event) =>
                      setTagFilter({
                        ...tagFilter,
                        tag_match_mode: event.target.value as TargetTagFilter['tag_match_mode'],
                      })
                    }
                  >
                    <option value="ANY">ANY</option>
                    <option value="ALL">ALL</option>
                    <option value="REGEX">REGEX</option>
                  </Select>
                </Field>
                <div className="space-y-1">
                  <Toggle
                    label="Case sensitive tags"
                    checked={tagFilter.tag_case_sensitive}
                    onChange={(tag_case_sensitive) => setTagFilter({ ...tagFilter, tag_case_sensitive })}
                  />
                </div>
              </div>
              <div className="flex justify-between">
                <Button type="button" variant="ghost" onClick={() => setStep(1)}>
                  Back
                </Button>
                <Button type="submit" disabled={saveSettings.isPending}>
                  {saveSettings.isPending ? 'Saving…' : 'Save & continue'}
                </Button>
              </div>
            </form>
          )}

          {step === 3 && (
            <div className="space-y-5">
              <div>
                <h2 className="text-lg font-semibold text-zinc-100">Radarr &amp; Sonarr</h2>
                <p className="text-sm text-zinc-400">
                  Optional: enter a Radarr or Sonarr URL and API key; Continue saves and tests what
                  you entered. Skip for now leaves both connections unsaved — you can add or rotate
                  API keys later under Settings.
                </p>
              </div>
              <ArrConnectionsPanel onSaveDraftsReady={registerArrSave} />
              <div className="flex justify-between">
                <Button
                  type="button"
                  variant="ghost"
                  onClick={() => setStep(2)}
                  disabled={arrSaving}
                >
                  Back
                </Button>
                <div className="flex gap-2">
                  <Button
                    type="button"
                    variant="ghost"
                    onClick={() => setStep(4)}
                    disabled={arrSaving}
                  >
                    Skip for now
                  </Button>
                  <Button
                    type="button"
                    onClick={() => void continueFromArr()}
                    disabled={arrSaving}
                  >
                    {arrSaving ? 'Saving…' : 'Continue'}
                  </Button>
                </div>
              </div>
            </div>
          )}

          {step === 4 && (
            <div className="space-y-5">
              <div>
                <h2 className="text-lg font-semibold text-zinc-100">Ready to go</h2>
                <p className="text-sm text-zinc-400">Review the configuration Dubarr will start with.</p>
              </div>
              <dl className="divide-y divide-ink-800 rounded-lg border border-ink-800">
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Administrator</dt>
                  <dd className="text-zinc-200">{username || 'created'}</dd>
                </div>
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Watch / vault</dt>
                  <dd className="truncate font-mono text-xs text-zinc-300">
                    {storage.watch_dir} · {storage.vault_dir}
                  </dd>
                </div>
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Donor languages</dt>
                  <dd className="text-zinc-200">{languages.donor_languages.join(', ') || '—'}</dd>
                </div>
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Target languages</dt>
                  <dd className="text-zinc-200">{languages.target_languages.join(', ') || '—'}</dd>
                </div>
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Reference languages</dt>
                  <dd className="text-zinc-200">
                    {languages.reference_languages.join(', ') || '—'}
                  </dd>
                </div>
                <div className="flex justify-between gap-4 px-3 py-2 text-sm">
                  <dt className="text-zinc-500">Required tags</dt>
                  <dd className="text-zinc-200">
                    {tagFilter.required_filename_tags.join(', ') || 'none'}
                  </dd>
                </div>
              </dl>
              <p className="text-xs text-zinc-500">
                Security is configured from Settings → Security once the appliance is running.
              </p>
              <div className="flex justify-between">
                <Button type="button" variant="ghost" onClick={() => setStep(3)}>
                  Back
                </Button>
                <Button type="button" onClick={() => navigate('/library', { replace: true })}>
                  Open Library
                </Button>
              </div>
            </div>
          )}
        </div>

        {/* Secondary escape route. Rendered only once the administrator exists
            (step 0 is mandatory) and before the Finish step, where 'Open Library'
            is the same action. It writes nothing itself; an arr save already in
            flight may still land. */}
        {step >= 1 && step < STEPS.length - 1 && (
          <div className="mt-6 flex flex-col items-center gap-2 text-center text-xs">
            <p className="text-zinc-600">
              Settings can be changed later under Settings → each section saves independently.
            </p>
            {/* Local `storage` still holds DEFAULT_SETTINGS until the settings
                query resolves, so a wrong warning would flash for operators who
                already have paths persisted. Only warn once data has settled. */}
            {!settings.isPending && settings.data !== undefined && unsetParts.length > 0 && (
              <p className="text-amber-300/80">
                Still unset: {unsetParts.join(', ')}. You can finish these under Settings.
              </p>
            )}
            {/* Stays enabled while a save is in flight: it stops the loop
                before the next product is tested or saved, and it never
                touches the step, so leaving cannot race the save's later step
                advance. A save already in flight may still land. */}
            <Button type="button" variant="ghost" size="sm" onClick={skipSetup}>
              Set up later
            </Button>
          </div>
        )}
      </div>
    </div>
  )
}
