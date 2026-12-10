import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { GeoOfflineStorage } from '@/api/geodata'
import { makeArea, makeOfflineStorage } from './geodataTestData'
import OfflineMapSection from './OfflineMapSection'

const mocks = vi.hoisted(() => ({
  estimate: vi.fn(),
  start: vi.fn(),
  retry: vi.fn(),
  putSettings: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  estimateOfflineUpdate: mocks.estimate,
  requestOfflineUpdate: mocks.start,
  retryOfflineCells: mocks.retry,
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: vi.fn(async () => ({
    geodata: {
      offline_refresh_days: { value: '30', source: 'default' },
      offline_move_budget_gb: { value: '20', source: 'default' },
    },
  })),
  putAdminSettings: mocks.putSettings,
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

const areas = [makeArea({ id: 'region-a', label: 'Region A' }), makeArea({ id: 'region-b', label: 'Region B' })]

function renderSection(offline: GeoOfflineStorage, props: { actionsDisabled?: boolean } = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  )
  return render(<OfflineMapSection offline={offline} areas={areas} {...props} />, { wrapper })
}

describe('OfflineMapSection', () => {
  beforeEach(() => {
    for (const m of Object.values(mocks)) m.mockReset()
    mocks.estimate.mockResolvedValue({ to_build: '20261214', cells: 3, bytes: 1_500_000_000 })
    mocks.start.mockResolvedValue({ status: 'requested' })
    mocks.retry.mockResolvedValue({ status: 'requested' })
    mocks.putSettings.mockResolvedValue({ status: 'ok', changed: [] })
  })

  it('shows what is served, the target and newest build, the overview and the cells', () => {
    renderSection(makeOfflineStorage())
    expect(screen.getByText('die verwaltete Offline-Karte')).toBeInTheDocument()
    expect(screen.getByText('lokal auf diesem Server')).toBeInTheDocument()
    expect(screen.getByText('Stand 07.12.2026 (Kachelschema 4.0.0)')).toBeInTheDocument()
    expect(screen.getByText('52 MB, Stand 07.12.2026')).toBeInTheDocument()
    expect(screen.getByText('7 von 7 · 3 GB')).toBeInTheDocument()
    expect(screen.getByText('Stand 07.12.2026: 7 Zellen')).toBeInTheDocument()
    expect(screen.getByText('Region A: Stufe 13 · 4 Zellen · 2 GB')).toBeInTheDocument()
    expect(screen.getByText('Region B: Stufe 12 · 3 Zellen · 1 GB')).toBeInTheDocument()
    expect(screen.queryByText('Fehlgeschlagene Zellen')).not.toBeInTheDocument()
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  })

  it('names a target the installed version cannot render and a missing overview', () => {
    renderSection(
      makeOfflineStorage({
        overview: null,
        target: { build: '20261207', schema_version: '5.0.0', schema_compatible: false },
      }),
    )
    expect(screen.getByText(/diese Version stellt das Schema nicht dar/)).toBeInTheDocument()
    expect(screen.getByText('noch nicht gebaut')).toBeInTheDocument()
  })

  it('shows the move with its progress and the cells per schema while a schema move runs', () => {
    renderSection(
      makeOfflineStorage({
        move: { to_build: '20261214', since: '2026-12-09T03:00:00Z', done: 2, total: 7, failed: 1 },
        schemas: [
          { major: 5, cells: 2 },
          { major: 4, cells: 5 },
        ],
        cells: {
          desired: 7,
          present: 7,
          failed: 0,
          working: 1,
          bytes: 3 * 1024 ** 3,
          builds: [
            { build: '20261214', cells: 2 },
            { build: '20261207', cells: 5 },
          ],
        },
      }),
    )
    expect(screen.getByText(/Offline-Karte wird auf Stand 14\.12\.2026 gehoben: 2 von 7 Zellen/)).toBeInTheDocument()
    expect(screen.getByText(/1 Zelle ist fehlgeschlagen\./)).toBeInTheDocument()
    expect(
      screen.getByRole('progressbar', { name: 'Fortschritt der Aktualisierung der Offline-Karte' }),
    ).toHaveAttribute('value', '2')
    expect(screen.getByText('Schema 5: 2 Zellen')).toBeInTheDocument()
    expect(screen.getByText('Schema 4: 5 Zellen')).toBeInTheDocument()
    expect(screen.getByText(/1 in Arbeit/)).toBeInTheDocument()
  })

  it('lists failed cells with their reason and retries them', async () => {
    renderSection(
      makeOfflineStorage({
        cells: { desired: 7, present: 6, failed: 1, working: 0, bytes: 1, builds: [] },
        errors: [
          { cell: '6/33/22', code: 'upstream_unavailable', params: null, at: '2026-12-09T03:00:00Z' },
          { cell: 'overview', code: 'insufficient_disk', params: { bytes: 2 * 1024 ** 3 }, at: null },
        ],
      }),
    )
    expect(screen.getByText(/^6\/33\/22: Die Quelle der Kartenkacheln war nicht erreichbar/)).toBeInTheDocument()
    expect(screen.getByText(/^Übersicht: Nicht genug Speicherplatz für die Zelle: es fehlen 2 GB/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(mocks.retry).toHaveBeenCalled())
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ title: 'Fehlgeschlagene Zellen werden erneut versucht.' }),
      ),
    )
  })

  it('shows the text of the server when retrying fails', async () => {
    mocks.retry.mockRejectedValue(new ApiError(409, '', { error: 'offline_nothing_failed' }))
    renderSection(
      makeOfflineStorage({
        errors: [{ cell: '6/33/22', code: 'timeout', params: null, at: null }],
      }),
    )
    await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', duration: 0 })),
    )
  })

  it('asks with the size of a dry run before it brings the map up to date', async () => {
    renderSection(makeOfflineStorage())
    await userEvent.click(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' }))
    const dialog = await screen.findByRole('dialog')
    expect(mocks.estimate).toHaveBeenCalled()
    expect(within(dialog).getByText('3 Zellen (1,4 GB) werden aus Stand 14.12.2026 geladen.')).toBeInTheDocument()
    expect(mocks.start).not.toHaveBeenCalled()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Starten' }))
    await waitFor(() => expect(mocks.start).toHaveBeenCalled())
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('closes the question without starting anything when it is cancelled', async () => {
    renderSection(makeOfflineStorage())
    await userEvent.click(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))
    expect(mocks.start).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('says so instead of asking when nothing would move', async () => {
    mocks.estimate.mockResolvedValue({ to_build: '20261207', cells: 0, bytes: 0 })
    renderSection(makeOfflineStorage())
    await userEvent.click(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ title: 'Die Offline-Karte ist bereits auf Stand 07.12.2026.' }),
      ),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shows why the size could not be calculated', async () => {
    mocks.estimate.mockRejectedValue(
      new ApiError(503, '', { error: 'offline_upstream_unavailable', details: { reason: 'unreachable' } }),
    )
    renderSection(makeOfflineStorage())
    await userEvent.click(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          title: 'Die Größe der Aktualisierung ließ sich nicht berechnen',
          message: expect.stringContaining('nicht erreichbar'),
        }),
      ),
    )
  })

  it('offers no update while no area uses the map or while no worker can build it', () => {
    const { unmount } = renderSection(
      makeOfflineStorage({
        mode: 'none',
        cells: { desired: 0, present: 0, failed: 0, working: 0, bytes: 0, builds: [] },
        areas: [],
        overview: null,
        target: null,
        latest_build: null,
        schemas: [],
      }),
    )
    expect(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' })).toBeDisabled()
    expect(screen.getByText(/Kein Gebiet nutzt die Offline-Karte/)).toBeInTheDocument()
    unmount()
    renderSection(makeOfflineStorage({ available: false, unavailable_reason: 'no_worker' }))
    expect(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' })).toBeDisabled()
    expect(
      screen.getByText(/Keine laufende Instanz hat das Verzeichnis der Offline-Karte eingebunden/),
    ).toBeInTheDocument()
  })

  it('warns when several instances build into a local store that the others do not see', () => {
    const { unmount } = renderSection(makeOfflineStorage())
    expect(screen.queryByText(/Andere Instanzen sehen die Archive nicht/)).not.toBeInTheDocument()
    unmount()
    renderSection(makeOfflineStorage({ local_store_not_shared: true }))
    expect(screen.getByText(/Andere Instanzen sehen die Archive nicht/)).toHaveTextContent('OFFLINE_MAP_STORE=s3')
  })

  it('blocks the actions while they are disabled', () => {
    renderSection(makeOfflineStorage({ errors: [{ cell: '6/1/1', code: 'timeout', params: null, at: null }] }), {
      actionsDisabled: true,
    })
    expect(screen.getByRole('button', { name: 'Auf neuesten Stand bringen' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Erneut versuchen' })).toBeDisabled()
  })

  it('shows the manually placed file as unused once the managed map is served', () => {
    const legacy = {
      present: true,
      path: 'data/tiles/basemap.pmtiles',
      bytes: 106_430_464,
      modified_at: '2026-11-02T10:00:00Z',
      replace_confirmed: true,
    }
    const { unmount } = renderSection(makeOfflineStorage({ legacy }))
    expect(screen.getByText('data/tiles/basemap.pmtiles · 101,5 MB · 02.11.2026')).toBeInTheDocument()
    expect(screen.getByText('Sie wird nicht mehr angezeigt und kann von Hand gelöscht werden.')).toBeInTheDocument()
    unmount()
    renderSection(makeOfflineStorage({ mode: 'legacy', legacy }))
    expect(screen.getByText('die von Hand abgelegte Datei')).toBeInTheDocument()
    expect(screen.getByText(/Sie wird angezeigt, bis die verwaltete Offline-Karte fertig ist/)).toBeInTheDocument()
  })

  it('saves the two settings and refuses values outside the range', async () => {
    renderSection(makeOfflineStorage())
    const days = screen.getByLabelText('Aktualisieren nach')
    expect(days).toHaveValue(30)
    const save = within(days.closest('div')?.parentElement as HTMLElement).getByRole('button', { name: 'Speichern' })
    expect(save).toBeDisabled()

    await userEvent.clear(days)
    await userEvent.type(days, '3')
    expect(screen.getByRole('alert')).toHaveTextContent('Gib eine ganze Zahl von 7 bis 365 ein.')
    expect(save).toBeDisabled()

    await userEvent.clear(days)
    await userEvent.type(days, '14')
    expect(save).toBeEnabled()
    await userEvent.click(save)
    await waitFor(() => expect(mocks.putSettings).toHaveBeenCalledWith({ 'geodata.offline_refresh_days': '14' }))

    const budget = screen.getByLabelText('Datenmenge je Lauf beim Heben auf einen neuen Stand')
    await userEvent.clear(budget)
    await userEvent.type(budget, '0')
    await userEvent.click(
      within(budget.closest('div')?.parentElement as HTMLElement).getByRole('button', { name: 'Speichern' }),
    )
    await waitFor(() => expect(mocks.putSettings).toHaveBeenCalledWith({ 'geodata.offline_move_budget_gb': '0' }))
  })
})
