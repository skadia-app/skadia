import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type {
  GarminConnection,
  GarminCurve,
  GarminEntry,
  GarminFailure,
  GarminHealth,
  GarminHealthKind,
} from '@/api/garminConnection'
import { GarminConnectionPanel } from './GarminConnectionPanel'

const api = vi.hoisted(() => ({
  fetchGarminState: vi.fn(),
  connectGarmin: vi.fn(),
  replaceGarminKey: vi.fn(),
  updateGarminSettings: vi.fn(),
  fetchFromGarmin: vi.fn(),
  retryGarminFailures: vi.fn(),
  selectGarminActivities: vi.fn(),
  compareGarmin: vi.fn(),
  disconnectGarmin: vi.fn(),
}))
vi.mock('@/api/garminConnection', () => api)
const jobs = vi.hoisted(() => ({ current: [] as { job_type: string; status: string }[] }))
vi.mock('@/lib/useActiveJobs', () => ({ useActiveJobs: () => ({ jobs: jobs.current }) }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ timezone: 'UTC', locale: 'de', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))

const KINDS: GarminHealthKind[] = ['daily', 'sleep', 'hrv', 'weight', 'fitness_age', 'courses']

/** The state of all kinds: read completely, except for what is given. */
function healthWith(changes: Partial<Record<GarminHealthKind, Partial<GarminHealth>>> = {}, all = {}): GarminHealth[] {
  return KINDS.map(kind => ({
    kind,
    enabled: true,
    complete: true,
    since: '2019-03-12',
    read_back_to: '2008-01-01',
    skipped: 0,
    problem: null,
    retry_at: null,
    ...all,
    ...(kind === 'courses' && { parts: curvesWith() }),
    ...changes[kind],
  }))
}
/** The three curves of the day, as far as in the example unless given otherwise. */
function curvesWith(...changes: Partial<GarminCurve>[]): GarminCurve[] {
  const since = { heart_rate: '2026-03-14', body_battery: '2024-06-03', oxygen: null }
  return (['heart_rate', 'body_battery', 'oxygen'] as const).map((kind, i) => ({
    kind,
    complete: true,
    since: since[kind],
    read_back_to: '2023-01-01',
    skipped: 0,
    problem: null,
    retry_at: null,
    ...changes[i],
  }))
}
const healthOff = healthWith({}, { enabled: false, complete: false, since: null, read_back_to: null })

const connected: GarminConnection = {
  id: 'c1',
  key_expires_on: '2027-02-01',
  since: '2026-05-16',
  earlier_since: null,
  selection_confirmed: true,
  interval_minutes: 60,
  paused: false,
  throttled_until: null,
  connected_at: '2026-06-15T08:00:00Z',
  next_fetch_at: '2026-06-15T13:05:00Z',
  fetched_at: '2026-06-15T12:05:00Z',
  new_activities: 2,
  problem: null,
  key_needed: false,
  counts: { present: 831, missing: 69, failed: 3, skipped: 4 },
  health: healthWith(),
}

const entry = (id: number, day: string): GarminEntry => ({
  garmin_activity_id: id,
  name: `Runde ${id}`,
  sport_type: 'running',
  sub_type: null,
  started_at_local: `${day}T07:30:00`,
  elapsed_time_s: 3600,
  distance_m: 10_000,
})

/** Shows the panel over a server that answers with the state it was left in. */
function show(place: 'import' | 'settings', connection: GarminConnection | null, failures: GarminFailure[] = []) {
  const server = { connection, failures }
  api.fetchGarminState.mockImplementation(async () => ({ ...server }))
  const leaves = (change: (input: never) => GarminConnection | null) => async (input: never) =>
    (server.connection = change(input))
  render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <GarminConnectionPanel place={place} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return leaves
}

const button = (name: string) => screen.getByRole('button', { name })

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-06-15T12:30:00Z') })
  jobs.current = []
})
afterEach(() => {
  vi.useRealTimers()
  vi.resetAllMocks()
})

describe('GarminConnectionPanel', () => {
  it('connects, shows what is missing and confirms the selection', async () => {
    const user = userEvent.setup()
    const open = { ...connected, selection_confirmed: false, counts: null, fetched_at: null, next_fetch_at: null }
    const leaves = show('import', null)
    api.connectGarmin.mockImplementation(leaves(() => open))
    api.compareGarmin.mockResolvedValue({
      connection: open,
      since: '2026-05-16',
      present: 5,
      missing: [entry(1, '2026-06-01'), entry(2, '2026-06-02'), entry(3, '2025-12-30')],
      failed: [entry(4, '2026-05-20')],
      skipped: [entry(5, '2026-05-21'), entry(6, '2026-05-22')],
    })
    api.selectGarminActivities.mockImplementation(leaves(() => connected))

    await user.click(await screen.findByRole('button', { name: 'Garmin verbinden' }))
    const submit = within(screen.getByRole('dialog')).getByRole('button', { name: 'Garmin verbinden' })
    expect(submit).toBeDisabled()
    await user.type(screen.getByLabelText('Schlüssel'), ' synthetic-key ')
    await user.click(submit)
    expect(api.connectGarmin).toHaveBeenCalledWith({
      api_key: 'synthetic-key',
      key_expires_on: null,
      since: 'all',
      health: true,
    })

    // Everything missing is chosen, and only the newest year is open.
    expect(await screen.findByRole('checkbox', { name: /Runde 2/ })).toBeChecked()
    expect(screen.queryByRole('checkbox', { name: /Runde 3/ })).toBeNull()
    expect(screen.getByText('Importieren: 4 · Auslassen: 0')).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: /Runde 1/ }))
    expect(screen.getByRole<HTMLInputElement>('checkbox', { name: 'Alle aus 2026' }).indeterminate).toBe(true)
    await user.click(screen.getByRole('checkbox', { name: 'Alle aus 2025' }))
    await user.click(button('Übersprungenes (2)'))
    expect(screen.getByRole('checkbox', { name: /Runde 5/ })).not.toBeChecked()
    await user.click(screen.getByRole('checkbox', { name: /Runde 5/ }))
    expect(screen.getByText('Importieren: 3 · Auslassen: 2')).toBeInTheDocument()
    await user.click(button('Auswahl bestätigen'))

    expect(api.selectGarminActivities.mock.calls[0][0]).toEqual({
      connection_id: 'c1',
      since: '2026-05-16',
      skip: [1, 3],
      load: [4, 5],
    })
    expect(await screen.findByText('Verbunden')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('keeps the key dialog open and names the reason if Garmin rejects the key', async () => {
    const user = userEvent.setup()
    show('import', null)
    api.connectGarmin.mockRejectedValue(new ApiError(422, '', { error: 'garmin_key_rejected' }))
    await user.click(await screen.findByRole('button', { name: 'Garmin verbinden' }))
    await user.selectOptions(screen.getByLabelText('Daten ab'), 'Letzte 30 Tage')
    const health = screen.getByRole('checkbox', { name: 'Gesundheitswerte übernehmen' })
    expect(health).toHaveAccessibleDescription(/Fitnessalter und die Tagesverläufe von Puls, Body Battery/)
    await user.click(health)
    await user.type(screen.getByLabelText('Schlüssel'), 'wrong{Enter}')
    // The server knows which day is 30 days ago.
    expect(api.connectGarmin.mock.calls[0][0]).toMatchObject({ since: undefined, health: false })
    expect(await screen.findByRole('alert')).toHaveTextContent('Garmin nimmt diesen Schlüssel nicht an.')
    expect(screen.getByLabelText('Schlüssel')).toHaveValue('wrong')
  })

  it.each([
    [new ApiError(500, '', { code: 'encryption_not_configured' }), /auf dem Server ENCRYPTION_KEY fehlt/],
    [new ApiError(429, ''), /viele Versuche/],
    [
      new ApiError(503, '', { error: 'garmin_throttled', details: { retry_at: '2026-06-15T13:10:00Z' } }),
      /möglich ab: heute 13:10/,
    ],
    [
      new ApiError(500, 'synthetic', { detail: 'synthetic' }),
      'Das hat nicht geklappt. Versuche es später noch einmal.',
    ],
  ])('explains why connecting failed: %s', async (error, text) => {
    const user = userEvent.setup()
    show('import', null)
    api.connectGarmin.mockRejectedValue(error)
    await user.click(await screen.findByRole('button', { name: 'Garmin verbinden' }))
    await user.type(screen.getByLabelText('Schlüssel'), 'synthetic{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent(text)
  })

  it('asks for another key if the list cannot be read with this one', async () => {
    const user = userEvent.setup()
    const leaves = show('import', { ...connected, selection_confirmed: false, counts: null })
    api.compareGarmin.mockRejectedValue(new ApiError(422, '', { error: 'garmin_key_rejected' }))
    api.replaceGarminKey.mockImplementation(leaves(() => connected))
    await user.click(await screen.findByRole('button', { name: 'Auswahl öffnen' }))
    await user.click(await screen.findByRole('button', { name: 'Neuen Schlüssel eintragen' }))
    expect(screen.queryByRole('checkbox', { name: 'Gesundheitswerte übernehmen' })).toBeNull()
    await user.type(screen.getByLabelText('Schlüssel'), 'another{Enter}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(api.replaceGarminKey).toHaveBeenCalledWith({ api_key: 'another', key_expires_on: null })
  })

  it('has the list read again if the connection changed meanwhile, and keeps the selection', async () => {
    const user = userEvent.setup()
    show('import', connected)
    api.compareGarmin.mockResolvedValue({
      connection: connected,
      since: 'all',
      present: 0,
      missing: [entry(1, '2026-06-01'), entry(2, '2026-06-02')],
      failed: [],
      skipped: [entry(3, '2026-06-03')],
    })
    api.selectGarminActivities.mockRejectedValueOnce(new ApiError(409, '', { error: 'garmin_selection_outdated' }))
    api.selectGarminActivities.mockResolvedValue(connected)
    await user.click(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' }))
    await user.click(await screen.findByRole('checkbox', { name: /Runde 1/ }))

    // Closing it by mistake loses nothing either.
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
    await user.click(button('Mit Garmin vergleichen'))
    await user.click(await screen.findByRole('button', { name: 'Auswahl bestätigen' }))
    await user.click(await screen.findByRole('button', { name: 'Liste neu laden' }))
    expect(await screen.findByRole('checkbox', { name: /Runde 1/ })).not.toBeChecked()
    await user.click(button('Auswahl bestätigen'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(api.compareGarmin).toHaveBeenCalledTimes(3)
    expect(api.selectGarminActivities.mock.calls[1][0]).toMatchObject({ skip: [1], load: [] })
  })

  it('forgets what is cancelled or taken back', async () => {
    const user = userEvent.setup()
    show('import', connected)
    const list = { connection: connected, since: 'all', present: 0, failed: [] }
    api.compareGarmin.mockResolvedValueOnce({
      ...list,
      missing: [entry(1, '2026-06-01'), entry(2, '2026-06-02')],
      skipped: [],
    })
    await user.click(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' }))
    await user.click(await screen.findByRole('checkbox', { name: /Runde 1/ }))
    await user.click(button('Abbrechen'))

    api.compareGarmin.mockResolvedValueOnce({
      ...list,
      missing: [entry(1, '2026-06-01'), entry(2, '2026-06-02')],
      skipped: [],
    })
    await user.click(button('Mit Garmin vergleichen'))
    expect(await screen.findByRole('checkbox', { name: /Runde 1/ })).toBeChecked()
    await user.click(screen.getByRole('checkbox', { name: /Runde 2/ }))
    await user.click(screen.getByRole('checkbox', { name: /Runde 2/ }))
    await user.keyboard('{Escape}')

    // The second one was imported and deleted meanwhile.
    api.compareGarmin.mockResolvedValueOnce({
      ...list,
      missing: [entry(1, '2026-06-01')],
      skipped: [entry(2, '2026-06-02')],
    })
    api.selectGarminActivities.mockResolvedValue(connected)
    await user.click(button('Mit Garmin vergleichen'))
    await user.click(await screen.findByRole('button', { name: 'Auswahl bestätigen' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(api.selectGarminActivities.mock.calls[0][0]).toMatchObject({ skip: [], load: [] })
  })

  it('says why the list cannot be read if the server lacks its key', async () => {
    const user = userEvent.setup()
    show('import', connected)
    api.compareGarmin.mockRejectedValue(
      new ApiError(503, '', { error: 'synthetic', code: 'encryption_not_configured' }),
    )
    await user.click(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' }))
    expect(await screen.findByText(/kann den Schlüssel nicht lesen, weil auf dem Server/)).toBeInTheDocument()
  })

  it('stays open while the selection is saved', async () => {
    const user = userEvent.setup()
    show('import', connected)
    api.compareGarmin.mockResolvedValue({
      connection: connected,
      since: 'all',
      present: 0,
      missing: [entry(1, '2026-06-01')],
      failed: [],
      skipped: [],
    })
    api.selectGarminActivities.mockReturnValue(new Promise(() => {}))
    await user.click(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' }))
    await user.click(await screen.findByRole('button', { name: 'Auswahl bestätigen' }))
    await user.keyboard('{Escape}')
    expect(button('Abbrechen')).toBeDisabled()
  })

  it('keeps the selection as it is while it is saved, and opens it again if that fails', async () => {
    const user = userEvent.setup()
    show('import', connected)
    api.compareGarmin.mockResolvedValue({
      connection: connected,
      since: 'all',
      present: 0,
      missing: [entry(1, '2026-06-01'), entry(2, '2026-06-02')],
      failed: [],
      skipped: [entry(3, '2026-06-03')],
    })
    let fail = (_: Error) => {}
    api.selectGarminActivities.mockReturnValueOnce(new Promise((_, reject) => (fail = reject)))
    api.selectGarminActivities.mockResolvedValue(connected)
    await user.click(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' }))
    await user.click(await screen.findByRole('checkbox', { name: /Runde 1/ }))
    await user.click(button('Übersprungenes (1)'))
    await user.click(button('Auswahl bestätigen'))

    const boxes = screen.getAllByRole('checkbox')
    expect(boxes).toHaveLength(7)
    for (const box of boxes) {
      expect(box).toBeDisabled()
      await user.click(box)
    }
    expect(screen.getByText('Importieren: 1 · Auslassen: 1')).toBeInTheDocument()

    fail(new ApiError(500, ''))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    for (const box of boxes) expect(box).toBeEnabled()
    await user.click(screen.getByRole('checkbox', { name: /Runde 2/ }))
    await user.click(button('Auswahl bestätigen'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(api.selectGarminActivities.mock.calls.map(([input]) => input.skip)).toEqual([[1], [2, 1]])
  })

  it('shows how far the import is and what failed', async () => {
    const user = userEvent.setup()
    show('import', connected, [
      {
        garmin_activity_id: 77,
        start_day: '2026-05-20',
        reason: 'no_file',
        attempts: 4,
        next_attempt_at: null,
      },
    ])
    expect(await screen.findByText('831 von 903 in Skadia')).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '831')
    expect(screen.getByText('69 fehlen noch · 3 fehlgeschlagen · 4 übersprungen')).toBeInTheDocument()
    expect(screen.getByText('Aktivitäten ab 16. Mai 2026')).toBeInTheDocument()
    expect(screen.getByText(/Letzter erfolgreicher Abruf: heute 12:05 · 2 neue Aktivitäten/)).toBeInTheDocument()
    expect(screen.getByText('Nächster Abruf: heute 13:05')).toBeInTheDocument()
    await user.click(screen.getByText('Fehlgeschlagen (1)'))
    expect(screen.getByText(/Garmin hat dazu keine Aufnahme/)).toBeVisible()
    api.retryGarminFailures.mockResolvedValue(connected)
    await user.click(button('Alle erneut versuchen'))
    expect(api.retryGarminFailures).toHaveBeenCalled()
  })

  it.each<[string, Partial<GarminConnection>, string, string[]]>([
    [
      'the selection is open',
      { selection_confirmed: false, counts: null, health: healthOff },
      'Auswahl offen',
      ['Auswahl öffnen'],
    ],
    [
      'health values are fetched while the selection is open',
      { selection_confirmed: false, counts: null },
      'Nächster Abruf: heute 13:05',
      ['Auswahl öffnen', 'Jetzt abrufen', 'Anhalten'],
    ],
    [
      'it is paused while the selection is open',
      { selection_confirmed: false, counts: null, paused: true },
      'Angehalten',
      ['Auswahl öffnen', 'Fortsetzen'],
    ],
    ['it is paused', { paused: true }, 'Angehalten', ['Fortsetzen', 'Mit Garmin vergleichen']],
    [
      'another key is needed',
      { key_needed: true },
      'Neuer Schlüssel nötig',
      ['Neuen Schlüssel eintragen', 'Mit Garmin vergleichen'],
    ],
    [
      'Garmin asked for a break',
      { throttled_until: '2026-06-15T12:45:00Z', problem: 'throttled' },
      'Garmin bittet um eine Pause. Weiter geht es ab: heute 12:45',
      ['Jetzt abrufen', 'Anhalten', 'Mit Garmin vergleichen'],
    ],
    [
      'an earlier day waits for its selection',
      { earlier_since: 'all' },
      'Der frühere Beginn (Alle Aktivitäten) gilt erst, wenn du die Auswahl bestätigst.',
      ['Auswahl öffnen', 'Jetzt abrufen', 'Anhalten', 'Früheren Beginn verwerfen'],
    ],
    [
      'the key cannot be read',
      { problem: 'key_unreadable' },
      'Skadia kann den gespeicherten Schlüssel nicht lesen. Trage ihn neu ein.',
      ['Neuen Schlüssel eintragen'],
    ],
    [
      'the server lacks its own key',
      { problem: 'no_encryption_key' },
      'Abruf nicht möglich',
      ['Jetzt abrufen', 'Anhalten'],
    ],
    [
      'Garmin has nothing in the period',
      { counts: { present: 0, missing: 0, failed: 0, skipped: 0 } },
      'In diesem Zeitraum gibt es bei Garmin keine Aktivitäten.',
      ['Jetzt abrufen', 'Anhalten', 'Mit Garmin vergleichen'],
    ],
    [
      'the fetch is due',
      { next_fetch_at: '2026-06-15T12:29:00Z' },
      'Der nächste Abruf startet gleich',
      ['Jetzt abrufen', 'Anhalten', 'Mit Garmin vergleichen'],
    ],
    [
      'the server names a new problem',
      { problem: 'synthetic_private' },
      'Der letzte Abruf ist vorzeitig beendet worden. Skadia versucht es wieder.',
      ['Jetzt abrufen', 'Anhalten', 'Mit Garmin vergleichen'],
    ],
  ])('offers what helps when %s', async (_, change, text, actions) => {
    show('import', { ...connected, ...change })
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.getAllByRole('button').map(b => b.textContent)).toEqual(actions)
  })

  it('tells that cancelling a job ends only the fetch that runs', async () => {
    jobs.current = [{ job_type: 'garmin.fetch', status: 'running' }]
    show('import', connected)
    expect(await screen.findByText('Abruf läuft')).toBeInTheDocument()
    expect(screen.getByText(/endet nur dieser Abruf/)).toBeInTheDocument()
    expect(button('Jetzt abrufen')).toBeDisabled()
  })

  it('says that a paused connection finishes what it began', async () => {
    jobs.current = [{ job_type: 'garmin.fetch', status: 'running' }]
    show('import', { ...connected, paused: true })
    expect(await screen.findByText('Skadia schließt noch ab, was gerade läuft.')).toBeInTheDocument()
  })

  it('takes back an earlier day', async () => {
    const user = userEvent.setup()
    const leaves = show('import', { ...connected, earlier_since: 'all' })
    api.updateGarminSettings.mockImplementation(leaves(() => connected))
    await user.click(await screen.findByRole('button', { name: 'Früheren Beginn verwerfen' }))
    expect(await screen.findByRole('button', { name: 'Mit Garmin vergleichen' })).toBeInTheDocument()
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({ since: '2026-05-16' })
  })

  it('changes when the key expires', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', { ...connected, key_expires_on: '2026-06-01' })
    api.updateGarminSettings.mockImplementation(
      leaves((change: Partial<GarminConnection>) => ({ ...connected, ...change })),
    )
    expect(await screen.findByText('Schlüssel seit 1. Juni 2026 abgelaufen')).toBeInTheDocument()
    const day = screen.getByLabelText('Schlüssel gültig bis')
    await user.clear(day)
    await user.type(day, '2027-06-01')
    await user.click(button('Übernehmen'))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Übernehmen' })).toBeNull())
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({ key_expires_on: '2027-06-01' })
  })

  it('opens the selection after an earlier day, and only then', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', connected)
    api.compareGarmin.mockReturnValue(new Promise(() => {}))
    api.updateGarminSettings.mockImplementation(
      leaves(({ since }: { since: string }) =>
        since === 'all' ? { ...connected, since: '2026-06-01', earlier_since: 'all' } : { ...connected, since },
      ),
    )
    const day = await screen.findByLabelText('Eigenes Datum')
    await user.clear(day)
    expect(screen.queryByRole('button', { name: 'Übernehmen' })).toBeNull()
    await user.type(day, '2026-06-01')
    await user.click(button('Übernehmen'))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Übernehmen' })).toBeNull())
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({ since: '2026-06-01' })
    expect(screen.queryByRole('dialog')).toBeNull()

    await user.selectOptions(screen.getByLabelText('Daten ab'), 'all')
    await user.click(button('Übernehmen'))
    expect(await screen.findByRole('dialog', { name: 'Mit Garmin vergleichen' })).toBeInTheDocument()
  })

  it('disconnects after a question that says what stays', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', connected)
    api.disconnectGarmin.mockImplementation(leaves(() => null))
    await user.click(await screen.findByRole('button', { name: 'Verbindung trennen' }))
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('Deine Aktivitäten, Gesundheitswerte und der Importverlauf bleiben.')
    await user.click(within(dialog).getByRole('button', { name: 'Verbindung trennen' }))
    expect(await screen.findByRole('button', { name: 'Garmin verbinden' })).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('does not count activities before their selection is confirmed', async () => {
    show('import', { ...connected, selection_confirmed: false, counts: null, new_activities: 0 })
    expect(await screen.findByText('Letzter erfolgreicher Abruf: heute 12:05')).toBeInTheDocument()
  })
})

describe('health values in the settings', () => {
  const row = (name: string) => screen.findByRole('switch', { name })

  it.each<[string, Partial<GarminHealth>, Partial<GarminConnection>, string]>([
    ['complete', {}, {}, 'Vollständig seit 12. März 2019'],
    ['complete without any value', { since: null }, {}, 'Garmin hat dazu keine Werte'],
    ['not read yet', { complete: false, read_back_to: null }, {}, 'Noch nichts gelesen'],
    ['reading', { complete: false, read_back_to: '2023-05-02' }, {}, 'Liest Verlauf, zurück bis Mai 2023'],
    ['left out', { skipped: 2 }, {}, 'Vollständig seit 12. März 2019 2 Tage ließen sich nicht vollständig übernehmen.'],
    [
      'refused',
      { complete: false, read_back_to: '2023-05-02', problem: 'refused', retry_at: '2026-06-15T13:30:00Z' },
      {},
      'Verlauf noch nicht vollständig, zurück bis Mai 2023 Garmin gibt diese Werte nicht heraus. Nächster Versuch: heute 13:30',
    ],
    [
      'stopped by a problem the page does not know',
      { problem: 'synthetic', retry_at: '2026-06-15T12:00:00Z' },
      {},
      'Vollständig seit 12. März 2019 Der Abruf dieser Werte ist fehlgeschlagen.',
    ],
    [
      'paused',
      { complete: false, read_back_to: '2023-05-02', problem: 'unavailable', retry_at: '2026-06-15T13:30:00Z' },
      { paused: true },
      'Verlauf noch nicht vollständig, zurück bis Mai 2023 Garmin hat diese Werte nicht geliefert.',
    ],
    [
      'throttled like everything else',
      { complete: false, read_back_to: '2023-05-02', problem: 'throttled', retry_at: '2026-06-15T12:45:00Z' },
      { throttled_until: '2026-06-15T12:45:00Z', problem: 'throttled' },
      'Verlauf noch nicht vollständig, zurück bis Mai 2023',
    ],
    ['switched off', { enabled: false, skipped: 2, problem: 'refused' }, {}, ''],
  ])('tells how far a kind is that is %s', async (_, sleep, change, text) => {
    show('settings', { ...connected, ...change, health: healthWith({ sleep }) })
    expect(await row('Schlaf')).toHaveAccessibleDescription(text)
  })

  const unread = { complete: false, since: null, read_back_to: null }
  const open = { complete: false, since: null, read_back_to: '2025-11-02' }
  const refused = { problem: 'refused', retry_at: '2026-06-15T13:30:00Z' }
  const older = 'Ältere Pulskurven gibt es nur im Archiv.'
  it.each<[string, Partial<GarminHealth>, Partial<GarminConnection>, string]>([
    ['complete', {}, {}, `Puls seit 14. März 2026 und Body Battery seit 3. Juni 2024 ${older}`],
    [
      'complete with days left out',
      { skipped: 2 },
      {},
      `Puls seit 14. März 2026 und Body Battery seit 3. Juni 2024 ${older} 2 Tage ließen sich nicht vollständig übernehmen.`,
    ],
    [
      'complete without any value',
      { parts: curvesWith({ since: null }, { since: null }) },
      {},
      `Garmin hat dazu keine Werte ${older}`,
    ],
    ['not read yet', { parts: curvesWith(unread, unread, unread) }, {}, 'Noch nichts gelesen'],
    [
      'being read',
      { parts: curvesWith(open, { ...open, read_back_to: '2025-08-09' }, unread) },
      {},
      'Liest Verlauf: Puls zurück bis November 2025 und Body Battery zurück bis August 2025 Sauerstoffsättigung noch nicht gelesen',
    ],
    [
      'partly complete',
      { parts: curvesWith({}, open) },
      {},
      `Puls seit 14. März 2026 Liest Verlauf: Body Battery zurück bis November 2025 ${older}`,
    ],
    [
      'paused',
      { parts: curvesWith({}, open) },
      { paused: true },
      `Puls seit 14. März 2026 Verlauf noch nicht vollständig: Body Battery zurück bis November 2025 ${older}`,
    ],
    [
      'refused for one curve',
      { parts: curvesWith({}, { ...open, ...refused }, open) },
      {},
      `Puls seit 14. März 2026 Liest Verlauf: Sauerstoffsättigung zurück bis November 2025 Verlauf noch nicht vollständig: Body Battery zurück bis November 2025 Body Battery: Garmin gibt diese Werte nicht heraus. Nächster Versuch: heute 13:30 ${older}`,
    ],
    [
      'refused for two curves, with the earlier attempt',
      { parts: curvesWith({ ...refused, retry_at: '2026-06-15T13:40:00Z' }, refused) },
      {},
      `Puls seit 14. März 2026 und Body Battery seit 3. Juni 2024 Puls und Body Battery: Garmin gibt diese Werte nicht heraus. Nächster Versuch: heute 13:30 ${older}`,
    ],
    [
      'refused altogether',
      { parts: curvesWith({ ...unread, ...refused }, { ...unread, ...refused }, { ...unread, ...refused }) },
      {},
      'Noch nichts gelesen Garmin gibt diese Werte nicht heraus. Nächster Versuch: heute 13:30',
    ],
    ['switched off', { enabled: false, skipped: 2, parts: curvesWith(refused) }, {}, ''],
  ])('tells how far the curves of the day are that are %s', async (_, courses, change, text) => {
    show('settings', { ...connected, ...change, health: healthWith({ courses }) })
    expect(await row('Tagesverläufe')).toHaveAccessibleDescription(text)
  })

  it('switches the curves of the day together', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', connected)
    api.updateGarminSettings.mockImplementation(
      leaves(() => ({ ...connected, health: healthWith({ courses: { enabled: false } }) })),
    )
    await user.click(await row('Tagesverläufe'))
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({ health: { courses: false } })
    await waitFor(async () => expect(await row('Tagesverläufe')).not.toBeChecked())
  })

  it('shows the other kinds if the server does not know the curves of the day', async () => {
    show('settings', { ...connected, health: healthWith().filter(({ kind }) => kind !== 'courses') })
    expect(await row('Fitnessalter')).toBeChecked()
    expect(screen.queryByRole('switch', { name: 'Tagesverläufe' })).toBeNull()
  })

  it('leaves them out if the server does not know them', async () => {
    show('settings', { ...connected, health: [] })
    expect(await screen.findByRole('button', { name: 'Neuen Schlüssel eintragen' })).toBeInTheDocument()
    expect(screen.queryByText('Gesundheitswerte')).not.toBeInTheDocument()
  })

  it('switches one kind, and shows the choice while it is saved', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', connected)
    let answer = () => {}
    api.updateGarminSettings.mockImplementationOnce(async (change: never) => {
      await new Promise<void>(resolve => (answer = resolve))
      return leaves(() => ({ ...connected, health: healthWith({ sleep: { enabled: false } }) }))(change)
    })
    await user.click(await row('Schlaf'))
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({ health: { sleep: false } })
    expect(await row('Schlaf')).not.toBeChecked()
    expect(await row('HRV')).toBeChecked()
    expect(screen.queryByRole('button', { name: 'Gesundheitswerte abrufen' })).toBeNull()
    answer()
    await waitFor(async () => expect(await row('Schlaf')).toHaveAccessibleDescription(''))
    expect(await row('Schlaf')).not.toBeChecked()
  })

  it('puts a switch back and says so if saving fails', async () => {
    const user = userEvent.setup()
    show('settings', connected)
    api.updateGarminSettings.mockRejectedValue(new ApiError(500, ''))
    await user.click(await row('Schlaf'))
    expect(await screen.findByRole('alert')).toHaveTextContent('Das hat nicht geklappt.')
    expect(await row('Schlaf')).toBeChecked()
  })

  it('switches everything on with one button', async () => {
    const user = userEvent.setup()
    const leaves = show('settings', { ...connected, health: healthOff })
    api.updateGarminSettings.mockImplementation(leaves(() => connected))
    await user.click(await screen.findByRole('button', { name: 'Gesundheitswerte abrufen' }))
    expect(api.updateGarminSettings.mock.calls[0][0]).toEqual({
      health: { daily: true, sleep: true, hrv: true, weight: true, fitness_age: true, courses: true },
    })
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Gesundheitswerte abrufen' })).toBeNull())
    for (const box of screen.getAllByRole('switch')) expect(box).toBeChecked()
  })
})

describe('health values on the import page', () => {
  const open = { complete: false, read_back_to: '2023-05-02' }
  it.each<[string, Partial<GarminConnection>]>([
    ['aktuell', {}],
    ['liest Verlauf', { health: healthWith({ hrv: open }) }],
    ['liest Verlauf', { health: healthWith({ hrv: open }), selection_confirmed: false, counts: null }],
    ['Verlauf noch nicht vollständig', { health: healthWith({ hrv: open }), problem: 'other_import' }],
    [
      'Verlauf noch nicht vollständig',
      {
        health: healthWith({ hrv: { ...open, problem: 'throttled' } }),
        problem: 'throttled',
        throttled_until: '2026-06-15T12:45:00Z',
      },
    ],
    ['1 Problem', { health: healthWith({ sleep: { problem: 'refused' } }) }],
    ['2 Probleme', { health: healthWith({ sleep: { problem: 'refused' }, hrv: { ...open, problem: 'new' } }) }],
    ['werden gerade nicht abgerufen', { paused: true, health: healthWith({ sleep: { problem: 'refused' } }) }],
    ['liest Verlauf', { health: healthWith({ courses: { complete: false, parts: curvesWith({}, open) } }) }],
    [
      '1 Problem',
      {
        health: healthWith({
          courses: {
            complete: false,
            problem: 'throttled',
            parts: curvesWith({ problem: 'throttled' }, { ...open, problem: 'refused' }, { problem: 'refused' }),
          },
        }),
        throttled_until: '2026-06-15T12:45:00Z',
      },
    ],
    ['werden gerade nicht abgerufen', { key_needed: true }],
    ['werden gerade nicht abgerufen', { problem: 'no_encryption_key' }],
  ])('are summed up as: %s', async (text, change) => {
    show('import', { ...connected, ...change })
    expect(await screen.findByText(`Gesundheitswerte: ${text}`)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Ansehen' })).toHaveAttribute('href', '/settings?tab=import')
  })

  it('lead to the switches if all are off', async () => {
    show('import', { ...connected, health: healthOff })
    expect(await screen.findByText('Gesundheitswerte: ausgeschaltet')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Einschalten' })).toHaveAttribute('href', '/settings?tab=import')
  })
})
