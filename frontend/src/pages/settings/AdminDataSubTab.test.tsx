import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { fetchGeoAreas, type GeoArea, type GeoStorage } from '@/api/geodata'
import { fetchTaskSettings, type TaskSchedule } from '@/api/tasks'
import {
  CATALOG,
  capabilitiesWith,
  emptyPlanArea,
  makeAdminRequest,
  defaultsWithPolicy,
  storageWithCleanup,
  makeArea,
  makeOfflineStorage,
  makePlan,
  planFilesystem,
  plannedChange,
} from '@/components/geodata/geodataTestData'
import AdminDataSubTab from './AdminDataSubTab'

const mocks = vi.hoisted(() => ({
  areas: [] as unknown[],
  storage: null as unknown,
  schedules: [] as unknown[],
  caps: null as unknown,
  plan: vi.fn(),
  action: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
  cancelRun: vi.fn(),
  addToast: vi.fn(),
  putSettings: vi.fn(async () => ({ status: 'ok', changed: [] })),
  defaults: null as unknown,
  putDefaults: vi.fn(),
  catalog: [] as unknown[],
  suggestions: [] as unknown[],
  planChange: vi.fn(),
  discard: vi.fn(),
  requests: [] as unknown[],
  create: vi.fn(),
}))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchGeoAreas: vi.fn(async () => mocks.areas),
  fetchGeodataStorage: vi.fn(async () => mocks.storage),
  fetchGeodataDefaults: vi.fn(async () => mocks.defaults ?? { features: ['osm_data', 'elevation'], auto_update: true }),
  putGeodataDefaults: mocks.putDefaults,
  fetchGeodataCatalog: vi.fn(async () => mocks.catalog),
  fetchGeodataSuggestions: vi.fn(async () => mocks.suggestions),
  planGeodataChanges: mocks.plan,
  requestGeoAreaAction: mocks.action,
  updateGeoArea: mocks.update,
  deleteGeoArea: mocks.remove,
  planGeoAreaChange: mocks.planChange,
  discardGeoPlannedChange: mocks.discard,
  fetchAdminGeoAreaRequests: vi.fn(async () => ({ requests: mocks.requests, next_cursor: null })),
  createGeoArea: mocks.create,
}))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: vi.fn(async () => ({
    geodata: {
      max_bbox_sq_deg: { value: '25', source: 'default' },
      requests_enabled: { value: 'false', source: 'default' },
    },
  })),
  putAdminSettings: mocks.putSettings,
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchTaskSchedules: vi.fn(async () => mocks.schedules),
  fetchTaskSettings: vi.fn(async () => ({ 'tasks.timezone': 'Europe/Berlin' })),
  cancelTaskRun: mocks.cancelRun,
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.caps, isLoading: false }),
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => ({ jobs: [] }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/components/DEMSettings', () => ({ DEMSettings: () => <div>DEMSettings</div> }))

// The rectangle map is tested in BBoxPicker.test.tsx; here a stand-in shows the rectangle it gets.
vi.mock('@/lib/maplibre', () => ({}))
vi.mock('@/components/geodata/BBoxPicker', async importOriginal => ({
  ...(await importOriginal<typeof import('@/components/geodata/BBoxPicker')>()),
  default: (props: { value: unknown }) => <div data-testid="bbox-picker" data-value={JSON.stringify(props.value)} />,
}))

function refreshSchedule(overrides: Partial<TaskSchedule> = {}): TaskSchedule {
  return {
    id: 'refresh',
    task_key: 'geodata.refresh',
    builtin: true,
    timing_locked: false,
    required: false,
    retired: false,
    label: null,
    params: { redownload: 'never' },
    timing: { kind: 'calendar', frequency: 'weekly', every: 1, weekday: 1, time: '04:00', timezone: 'UTC' },
    enabled: true,
    next_run_at: '2026-12-14T04:00:00Z',
    last_run_at: null,
    last_status: null,
    last_error: null,
    last_job_id: null,
    consecutive_failures: 0,
    running_job_id: null,
    rerun_requested: false,
    ...overrides,
  }
}

const storage: GeoStorage = {
  filesystems: [
    { volumes: ['osm', 'dem', 'routing', 'database'], free_bytes: 30 * 1024 ** 3, total_bytes: 500 * 1024 ** 3 },
  ],
  kinds: [{ kind: 'dem_cell', count: 36, bytes: 900 * 1024 ** 2 }],
  sources: { count: 1, bytes: 724 * 1024 ** 2 },
  database: { osm_bytes: 5 * 1024 ** 3 },
  unassigned_osm_rows: 0,
}

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="location">{loc.search}</div>
}

function wrapperAt(url: string) {
  return function Wrapper({ children }: { children: ReactNode }) {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return (
      <MemoryRouter initialEntries={[url]}>
        <QueryClientProvider client={qc}>
          {children}
          <LocationProbe />
        </QueryClientProvider>
      </MemoryRouter>
    )
  }
}

const wrapper = wrapperAt('/settings?tab=admin&section=data')

function row(name: string) {
  return screen.getByRole('rowheader', { name }).closest('tr') as HTMLElement
}

describe('AdminDataSubTab', () => {
  beforeEach(() => {
    mocks.areas = [makeArea()] as GeoArea[]
    mocks.storage = storage
    mocks.schedules = [refreshSchedule()]
    mocks.caps = capabilitiesWith([
      'osm_import',
      'dem_correction',
      'brouter_segment_download',
      'routing_tiles',
      'coverage',
      'osm_enrichment',
      'segment_osm_lift_import',
      'brouter_segment_build',
    ])
    mocks.plan.mockReset()
    mocks.plan.mockImplementation(async () => makePlan({ areas: [emptyPlanArea('region-a')] }))
    mocks.action.mockReset()
    mocks.action.mockResolvedValue(undefined)
    mocks.update.mockReset()
    mocks.update.mockImplementation(async () => makeArea())
    mocks.remove.mockReset()
    mocks.remove.mockResolvedValue(undefined)
    mocks.cancelRun.mockReset()
    mocks.cancelRun.mockResolvedValue(undefined)
    mocks.addToast.mockReset()
    mocks.defaults = null
    mocks.catalog = []
    mocks.suggestions = []
    mocks.planChange.mockReset()
    mocks.planChange.mockResolvedValue({ id: 'pc-1', run_at: '2099-07-14T22:00:00Z', delete: true })
    mocks.discard.mockReset()
    mocks.discard.mockResolvedValue(undefined)
    mocks.requests = []
    mocks.create.mockReset()
    mocks.create.mockImplementation(async () => makeArea())
    mocks.putDefaults.mockReset()
    mocks.putDefaults.mockImplementation(async (u: object) => ({ ...defaultsWithPolicy(), ...u }))
  })

  it('edits the largest rectangle area in the server defaults', async () => {
    mocks.putSettings.mockClear()
    render(<AdminDataSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Server-Standard' }))
    const input = await screen.findByLabelText('Größte Fläche eines Rechteck-Gebiets')
    expect(input).toHaveValue(null)
    expect(input).toHaveAttribute('placeholder', '25')
    expect(screen.getByText('Größte Fläche eines Rechteck-Gebiets in Quadratgrad (Breite × Höhe).')).toBeInTheDocument()
    const save = input.closest('div')?.querySelector('button') as HTMLButtonElement
    expect(save).toBeDisabled()

    await userEvent.type(input, '401')
    expect(screen.getByRole('alert')).toHaveTextContent('Gib eine Zahl von 0.0025 bis 400 ein.')
    expect(save).toBeDisabled()

    await userEvent.clear(input)
    await userEvent.type(input, '100')
    expect(save).toBeEnabled()
    await userEvent.click(save)
    await waitFor(() => expect(mocks.putSettings).toHaveBeenCalledWith({ 'geodata.max_bbox_sq_deg': '100' }))
  })

  it('saves the feature standard and the derived-data settings separately', async () => {
    mocks.defaults = defaultsWithPolicy()
    render(<AdminDataSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Server-Standard' }))
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Kartendaten' }))
    const [featureSave] = screen.getAllByRole('button', { name: 'Speichern' })
    await userEvent.click(featureSave)
    await waitFor(() => expect(mocks.putDefaults).toHaveBeenCalled())
    expect(mocks.putDefaults.mock.lastCall?.[0]).toEqual({ features: ['elevation'], auto_update: true })
    expect(screen.getByLabelText('Abgeleitete Daten neu bauen')).toHaveValue('manual')
  })

  it('has a place for every part of the former map page', async () => {
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByRole('rowheader', { name: 'Region A' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Region hinzufügen' })).toBeEnabled()
    expect(
      screen.getByText(/30 GB frei \(Kartendaten, Höhe, Routing und Datenbank auf einem Laufwerk\)/),
    ).toBeInTheDocument()
    for (const name of [
      'Statistik',
      'Dienste',
      'Server-Standard',
      'Daten ohne Gebiet',
      'Höhendaten-Details',
      'Experten-Aktionen',
    ]) {
      expect(screen.getByRole('button', { name })).toHaveAttribute('aria-expanded', 'false')
    }
    expect(await screen.findByText(/Nächste Aktualisierung: .*\(wöchentlich Mo 04:00 UTC\)/)).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Experten-Aktionen' }))
    for (const name of ['Anreichern wiederholen', 'Lift-Segmente importieren']) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument()
    }
    // Landmarks are rebuilt with the derived data of an area, segments by the
    // segment setting of the server.
    for (const name of ['Landmarken neu berechnen', 'BRouter-Segmente lokal bauen']) {
      expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
    }
    await userEvent.click(screen.getByRole('button', { name: 'Höhendaten-Details' }))
    expect(screen.getByText('DEMSettings')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Dienste' }))
    expect(screen.getByText('BadRouter')).toBeInTheDocument()
  })

  it('opens the area dialog on the rectangle tab over data without an area', async () => {
    mocks.storage = storageWithCleanup()
    render(<AdminDataSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Daten ohne Gebiet' }))
    const group = screen.getByText(/2 Zellen · 2 GB/).closest('li') as HTMLElement
    const create = within(group).getByRole('button', { name: 'Gebiet hier anlegen …' })
    await waitFor(() => expect(create).toBeEnabled())
    await userEvent.click(create)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('tab', { name: 'Ausschnitt zeichnen' })).toHaveAttribute('aria-selected', 'true')
    expect(within(dialog).getByTestId('bbox-picker')).toHaveAttribute(
      'data-value',
      JSON.stringify({ min_lon: 1.875, min_lat: 50, max_lon: 8.125, max_lat: 54 }),
    )
    expect(within(dialog).getByRole('note')).toHaveTextContent(/auf die erlaubte Größe verkleinert/)
  })

  it('adds a suggested country with the analysis preset from the suggestions', async () => {
    mocks.catalog = CATALOG
    mocks.suggestions = [
      {
        region_id: 'region-c',
        label: 'Region C',
        iso: [],
        own_activities: 0,
        other_users: 3,
        own_bbox: null,
        area_id: null,
      },
    ]
    render(<AdminDataSubTab />, { wrapper })
    const list = await screen.findByRole('list', { name: 'Vorschläge aus Aktivitäten' })
    const add = within(list).getByRole('button', { name: 'Region C: Land hinzufügen' })
    await waitFor(() => expect(add).toBeEnabled())
    await userEvent.click(add)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('tab', { name: 'Land wählen' })).toHaveAttribute('aria-selected', 'true')
    expect(await within(dialog).findByText('Ausgewählt: Region C')).toBeInTheDocument()
    expect(within(dialog).getByRole('checkbox', { name: /^Höhendaten/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ })).not.toBeChecked()
  })

  it('opens a named rectangle around the own activities from the suggestions', async () => {
    mocks.suggestions = [
      {
        region_id: 'region-c',
        label: 'Region C',
        iso: [],
        own_activities: 2,
        other_users: 0,
        own_bbox: { min_lon: 84, min_lat: 27.5, max_lon: 84.5, max_lat: 28 },
        area_id: null,
      },
    ]
    render(<AdminDataSubTab />, { wrapper })
    const list = await screen.findByRole('list', { name: 'Vorschläge aus Aktivitäten' })
    const around = within(list).getByRole('button', { name: 'Region C: Ausschnitt um meine Aktivitäten' })
    await waitFor(() => expect(around).toBeEnabled())
    await userEvent.click(around)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('tab', { name: 'Ausschnitt zeichnen' })).toHaveAttribute('aria-selected', 'true')
    expect(within(dialog).getByTestId('bbox-picker')).toHaveAttribute(
      'data-value',
      JSON.stringify({ min_lon: 83.8, min_lat: 27.3, max_lon: 84.7, max_lat: 28.2 }),
    )
    expect(within(dialog).getByLabelText('Name')).toHaveValue('Region C (Ausschnitt)')
    expect(within(dialog).queryByRole('note')).not.toBeInTheDocument()
  })

  it('changes the existing area of a suggested country instead of adding it', async () => {
    mocks.areas = [makeArea(), makeArea({ id: 'region-c', label: 'Region C', features: ['routing_brouter'] })]
    mocks.suggestions = [
      {
        region_id: 'region-c',
        label: 'Region C',
        iso: [],
        own_activities: 1,
        other_users: 0,
        own_bbox: { min_lon: 84, min_lat: 27.5, max_lon: 84, max_lat: 27.5 },
        area_id: 'region-c',
      },
    ]
    render(<AdminDataSubTab />, { wrapper })
    const list = await screen.findByRole('list', { name: 'Vorschläge aus Aktivitäten' })
    const edit = within(list).getByRole('button', { name: 'Region C: Funktionen ändern' })
    await waitFor(() => expect(edit).toBeEnabled())
    await userEvent.click(edit)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('heading', { name: 'Funktionen ändern – Region C' })).toBeInTheDocument()
    expect(within(dialog).getByRole('checkbox', { name: /^Kartendaten/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Höhendaten/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ })).toBeChecked()
  })

  it('opens the rectangle dialog from a link and removes the link parameters', async () => {
    render(<AdminDataSubTab />, {
      wrapper: wrapperAt('/settings?tab=admin&section=data&add=bbox&bbox=10.5,45.5,11.2,46.1'),
    })
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('tab', { name: 'Ausschnitt zeichnen' })).toHaveAttribute('aria-selected', 'true')
    expect(within(dialog).getByTestId('bbox-picker')).toHaveAttribute(
      'data-value',
      JSON.stringify({ min_lon: 10.5, min_lat: 45.5, max_lon: 11.2, max_lat: 46.1 }),
    )
    expect(within(dialog).queryByRole('note')).not.toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('?tab=admin&section=data'))
  })

  it('selects the feature a link names in addition to the standard, with its requirements', async () => {
    render(<AdminDataSubTab />, {
      wrapper: wrapperAt(
        '/settings?tab=admin&section=data&add=bbox&bbox=10.5,45.5,11.2,46.1&features=routing_badrouter',
      ),
    })
    const dialog = await screen.findByRole('dialog')
    // Standard: map and elevation data; the routing feature adds its requirement Umgebungsdaten.
    expect(within(dialog).getByRole('checkbox', { name: /^Routenplanung mit Vorschlägen \(BadRouter\)/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Umgebungsdaten/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Kartendaten/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ })).not.toBeChecked()
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('?tab=admin&section=data'))
  })

  it('warns when the feature a link names is not offered on this server', async () => {
    mocks.caps = capabilitiesWith(['osm_import', 'dem_correction', 'coverage'])
    render(<AdminDataSubTab />, {
      wrapper: wrapperAt(
        '/settings?tab=admin&section=data&add=bbox&bbox=10.5,45.5,11.2,46.1&features=routing_brouter,unknown',
      ),
    })
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).queryByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ })).not.toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'warning',
        title:
          'Dieser Server bietet die Funktion „Routenplanung (BRouter)“ nicht an. Ein neues Gebiet liefert ihre Daten deshalb nicht.',
      }),
    )
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('?tab=admin&section=data'))
  })

  it('shrinks a rectangle from a link to the allowed size and says it came from the link', async () => {
    render(<AdminDataSubTab />, { wrapper: wrapperAt('/settings?tab=admin&section=data&add=bbox&bbox=0,40,10,44') })
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('note')).toHaveTextContent(/^Der vorgeschlagene Ausschnitt ist größer/)
  })

  it('warns about an invalid rectangle in a link and opens nothing', async () => {
    render(<AdminDataSubTab />, { wrapper: wrapperAt('/settings?tab=admin&section=data&add=bbox&bbox=10,abc,11') })
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title: expect.stringMatching(/^Der Ausschnitt aus dem Link ist ungültig/),
        }),
      ),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('?tab=admin&section=data'))
  })

  it('opens nothing from a link while the existing geodata is being taken over', async () => {
    mocks.storage = { ...storage, adopted: false }
    render(<AdminDataSubTab />, {
      wrapper: wrapperAt('/settings?tab=admin&section=data&add=bbox&bbox=10.5,45.5,11.2,46.1'),
    })
    await waitFor(() => expect(screen.getByTestId('location').textContent).not.toMatch(/add=|bbox=/))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shows the state of the landmark data when the server reports it', async () => {
    mocks.storage = {
      ...storage,
      landmarks: {
        state: 'failed',
        outdated: false,
        error: { code: 'routing_landmarks_failed', params: { failures: 1 } },
      },
    }
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByTestId('landmarks-status')).toHaveTextContent(
      'Routing-Landmarken: Das Berechnen ist fehlgeschlagen. Der nächste Lauf versucht es erneut.',
    )
  })

  it('shows no landmark state on a server without it', async () => {
    mocks.storage = storage
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    expect(screen.queryByTestId('landmarks-status')).not.toBeInTheDocument()
  })

  it('shows the extracts of rectangle areas in the storage details', async () => {
    mocks.storage = storageWithCleanup()
    render(<AdminDataSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Details' }))
    expect(screen.getByText('Ausschnitte der Rechteck-Gebiete')).toBeInTheDocument()
    expect(screen.getByText('1 · 80 MB')).toBeInTheDocument()
  })

  it('links the schedule hint to Aufgaben and says when automatic updates are off', async () => {
    mocks.schedules = [refreshSchedule({ enabled: false })]
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByText(/Automatische Updates sind ausgeschaltet\./)).toBeInTheDocument()
    expect(screen.getByText('automatische Updates aus (Zeitplan ausgeschaltet)')).toBeInTheDocument()
    // The row hint and the line below the table both lead to Aufgaben.
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'ändern unter Aufgaben' }))
    expect(screen.getByTestId('location')).toHaveTextContent('section=tasks')
  })

  it('names map data without an area', async () => {
    mocks.storage = { ...storage, unassigned_osm_rows: 1200 }
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByText(/1200 Kartendatensätze gehören zu keinem Gebiet/)).toBeInTheDocument()
  })

  it('requests an update directly when its plan fits', async () => {
    render(<AdminDataSubTab />, { wrapper })
    await userEvent.click(
      within(await screen.findByRole('row', { name: /Region A/ })).getByRole('button', { name: 'Aktualisieren' }),
    )
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', {}))
    expect(mocks.plan).toHaveBeenCalledWith([{ op: 'refresh', id: 'region-a' }])
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'info' }))
  })

  it('asks to download again when the source is too old for an update', async () => {
    mocks.plan.mockImplementationOnce(async () =>
      makePlan({
        areas: [emptyPlanArea('region-a')],
        warnings: [
          {
            code: 'redownload_needed',
            params: { area: 'region-a', source: 'region-a', download_bytes: 4.9 * 1024 ** 3 },
          },
        ],
      }),
    )
    mocks.plan.mockResolvedValueOnce(makePlan({ totals: { ...makePlan().totals, download_bytes: 6 * 1024 ** 3 } }))
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
    expect(await screen.findByRole('heading', { name: 'Kartendatei zu alt für ein Update' })).toBeInTheDocument()
    expect(mocks.plan).toHaveBeenLastCalledWith([{ op: 'redownload', id: 'region-a' }])
    expect(mocks.action).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Neu laden (6 GB)' }))
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'redownload', {}))
  })

  it('starts an action anyway only after the override when its plan does not fit', async () => {
    mocks.plan.mockImplementation(async () =>
      makePlan({
        ok: false,
        totals: {
          download_bytes: 0,
          filesystems: [
            planFilesystem({
              volumes: ['osm'],
              need_bytes: 12 * 1024 ** 3,
              free_bytes: 2 * 1024 ** 3,
              missing_bytes: 11 * 1024 ** 3,
              ok: false,
            }),
          ],
          database_bytes: 0,
        },
      }),
    )
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
    const start = await screen.findByRole('button', { name: 'Trotzdem starten' })
    expect(start).toBeDisabled()
    await userEvent.click(screen.getByLabelText(/Trotzdem starten \(Speicherprüfung überspringen\)/))
    await userEvent.click(start)
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', { ignore_disk_check: true }))
  })

  it('retries directly when the retry fits', async () => {
    mocks.areas = [makeArea({ state: 'failed', last_error: { code: 'cancelled', step: 'osm_import' } })]
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'retry', {}))
    expect(mocks.plan).toHaveBeenCalledWith([{ op: 'retry', id: 'region-a' }])
  })

  it('lets a retry after a disk failure start anyway behind a confirmation', async () => {
    mocks.areas = [
      makeArea({
        state: 'attention',
        osm: { has_data: false, source_timestamp: null, generation: 0, last_import_failed: false },
        last_error: { code: 'insufficient_disk', params: { missing: [{ volumes: ['osm'], bytes: 3 * 1024 ** 3 }] } },
      }),
    ]
    mocks.plan.mockImplementation(async () =>
      makePlan({
        ok: false,
        totals: {
          download_bytes: 0,
          filesystems: [
            planFilesystem({ volumes: ['osm'], free_bytes: 20 * 1024 ** 3, missing_bytes: 3 * 1024 ** 3, ok: false }),
          ],
          database_bytes: 0,
        },
      }),
    )
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByRole('heading', { name: 'Region A erneut versuchen' })).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('es fehlen 3 GB')
    const start = screen.getByRole('button', { name: 'Trotzdem starten' })
    expect(start).toBeDisabled()
    await userEvent.click(screen.getByLabelText(/Trotzdem starten \(Speicherprüfung überspringen\)/))
    await userEvent.click(start)
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'retry', { ignore_disk_check: true }))
  })

  it('does not ask for informational warnings alone', async () => {
    mocks.plan.mockImplementation(async () =>
      makePlan({
        areas: [emptyPlanArea('region-a')],
        warnings: [
          { code: 'database_unchecked', params: { bytes: 1024 ** 3 } },
          { code: 'size_unknown', params: { source: 'region-a' } },
          { code: 'shared_cells', params: { area: 'region-a', kind: 'coverage_cell', areas: ['region-b'] } },
        ],
      }),
    )
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', {}))
    expect(screen.queryByRole('heading', { name: 'Region A aktualisieren' })).not.toBeInTheDocument()
  })

  it('asks when a warning needs a decision and lists the informational ones with it', async () => {
    mocks.plan.mockImplementation(async () =>
      makePlan({
        areas: [emptyPlanArea('region-a')],
        warnings: [
          { code: 'long_run', params: { area: 'region-a', seconds: 2 * 86400 } },
          { code: 'database_unchecked', params: { bytes: 1024 ** 3 } },
        ],
      }),
    )
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
    expect(await screen.findByRole('heading', { name: 'Region A aktualisieren' })).toBeInTheDocument()
    expect(screen.getByText(/Region A: dauert ca. 2 Tage/)).toBeInTheDocument()
    expect(screen.getByText(/Der Speicherplatz der Datenbank kann nicht geprüft werden/)).toBeInTheDocument()
    expect(mocks.action).not.toHaveBeenCalled()
  })

  it('requests rebuilding only the outdated cells without a plan and explains a refusal', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.areas = [
      makeArea({
        features: ['osm_data', 'coverage'],
        state: 'attention',
        features_status: {
          coverage: {
            state: 'outdated',
            cells_present: 4,
            cells_empty: 0,
            cells_failed: 0,
            cells_total: 4,
            cells_outdated: 4,
          },
        },
      }),
    ]
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Nur veraltete Zellen neu bauen' }))
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'rebuild_outdated', {}))
    expect(mocks.plan).not.toHaveBeenCalled()
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'info' }))

    mocks.action.mockRejectedValueOnce(new ApiError(422, '', { error: 'nothing_to_build' }))
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Nur veraltete Zellen neu bauen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: 'Das Gebiet hat keine Daten, die neu gebaut werden: weder Umgebungsdaten noch Routing-Daten.',
        }),
      ),
    )
    mocks.action.mockRejectedValueOnce(new ApiError(409, '', { error: 'area_working' }))
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Nur veraltete Zellen neu bauen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: 'Das Gebiet wird gerade angewendet. Baue die veralteten Zellen nach diesem Lauf neu.',
        }),
      ),
    )
  })

  it('names the reason when the server refuses the preview of an action', async () => {
    const { ApiError } = await import('@/api/client')
    mocks.plan.mockRejectedValue(new ApiError(409, '', { error: 'area_deleting' }))
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' }))
    expect(await screen.findByText('So nicht möglich: Das Gebiet wird gerade entfernt.')).toBeInTheDocument()
    expect(mocks.action).not.toHaveBeenCalled()
  })

  it('retries a failed removal', async () => {
    mocks.areas = [
      makeArea({ state: 'deleting', requested_ops: ['delete'], last_error: { code: 'osm_remove_failed' } }),
    ]
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    expect(within(row('Region A')).getByText(/^Entfernen fehlgeschlagen: /)).toBeInTheDocument()
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Erneut versuchen' }))
    await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'retry', {}))
  })

  it('cancels the run that applies an area after a confirmation', async () => {
    mocks.areas = [makeArea({ state: 'working', working_job_id: 'job-1' })]
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(within(row('Region A')).getByRole('button', { name: 'Abbrechen' }))
    expect(screen.getByRole('heading', { name: 'Geodaten-Arbeit für Region A abbrechen?' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Lauf abbrechen' }))
    await waitFor(() => expect(mocks.cancelRun).toHaveBeenCalledWith('job-1'))
    expect(mocks.plan).not.toHaveBeenCalled()
  })

  it('switches automatic updates from the row menu without a plan', async () => {
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Automatische Updates aus' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledWith('region-a', { auto_update: false }))
  })

  it('removes an area after a confirmation that names the freed map file', async () => {
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Entfernen' }))
    expect(screen.getByRole('heading', { name: 'Region A entfernen?' })).toBeInTheDocument()
    expect(screen.getByText(/Die Kartendatei \(690,5 MB\) wird gelöscht\./)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Entfernen' }))
    await waitFor(() => expect(mocks.remove).toHaveBeenCalledWith('region-a'))
  })

  it('plans the removal of an area from the row menu', async () => {
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Änderung planen …' }))
    const dialog = await screen.findByRole('dialog', { name: 'Änderung planen – Region A' })
    await waitFor(() => expect(within(dialog).getByText(/Zeitzone Europe\/Berlin/)).toBeInTheDocument())
    fireEvent.change(within(dialog).getByLabelText('Tag'), { target: { value: '2099-07-15' } })
    await userEvent.click(within(dialog).getByRole('radio', { name: 'Gebiet entfernen' }))
    await userEvent.click(within(dialog).getByRole('button', { name: 'Änderung planen …' }))
    expect(screen.getByText(/Die Kartendatei \(690,5 MB\) wird gelöscht\./)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Entfernen am 15.07.2099 planen' }))
    await waitFor(() => expect(mocks.planChange).toHaveBeenCalledWith('region-a', { date: '2099-07-15', delete: true }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('shows the planned changes of an area in the zone of the tasks and discards one', async () => {
    const change = plannedChange({ run_at: '2099-07-14T22:00:00Z' })
    mocks.areas = [makeArea({ planned_changes: [change] })]
    render(<AdminDataSubTab />, { wrapper })
    const list = await within(await waitFor(() => row('Region A'))).findByRole('list', {
      name: 'Geplante Änderungen',
    })
    await waitFor(() => expect(list).toHaveTextContent('ab 15.07.2099: Routenplanung (BRouter) entfernen'))
    await userEvent.click(within(list).getByRole('button', { name: 'Geplante Änderung ab 15.07.2099 verwerfen' }))
    await waitFor(() => expect(mocks.discard).toHaveBeenCalledWith(change.id))
  })

  it('says that a planned change is gone when discarding it finds none, and reloads the areas', async () => {
    const change = plannedChange({ run_at: '2099-07-14T22:00:00Z' })
    mocks.areas = [makeArea({ planned_changes: [change] })]
    mocks.discard.mockRejectedValue(
      new ApiError(404, '{}', { error: 'planned_change_not_found', message: 'planned change not found' }),
    )
    render(<AdminDataSubTab />, { wrapper })
    const list = await within(await waitFor(() => row('Region A'))).findByRole('list', {
      name: 'Geplante Änderungen',
    })
    const fetches = vi.mocked(fetchGeoAreas).mock.calls.length
    await userEvent.click(within(list).getByRole('button', { name: /^Geplante Änderung ab .* verwerfen$/ }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Geplante Änderung nicht verworfen',
          message: 'Die geplante Änderung gibt es nicht mehr. Sie wurde schon ausgeführt oder verworfen.',
        }),
      ),
    )
    expect(vi.mocked(fetchGeoAreas).mock.calls.length).toBeGreaterThan(fetches)
  })

  it('says that a running planned change can no longer be discarded', async () => {
    const change = plannedChange({ run_at: '2099-07-14T22:00:00Z' })
    mocks.areas = [makeArea({ planned_changes: [change] })]
    mocks.discard.mockRejectedValue(new ApiError(409, '{}', { error: 'planned_change_running', message: 'x' }))
    render(<AdminDataSubTab />, { wrapper })
    const list = await within(await waitFor(() => row('Region A'))).findByRole('list', {
      name: 'Geplante Änderungen',
    })
    await userEvent.click(within(list).getByRole('button', { name: /^Geplante Änderung ab .* verwerfen$/ }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          message: 'Die geplante Änderung wird gerade ausgeführt und lässt sich nicht mehr verwerfen.',
        }),
      ),
    )
  })

  it('keeps the discard button locked until the areas are reloaded', async () => {
    const change = plannedChange({ run_at: '2099-07-14T22:00:00Z' })
    mocks.areas = [makeArea({ planned_changes: [change] })]
    render(<AdminDataSubTab />, { wrapper })
    const list = await within(await waitFor(() => row('Region A'))).findByRole('list', {
      name: 'Geplante Änderungen',
    })
    let finishReload!: () => void
    vi.mocked(fetchGeoAreas).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finishReload = () => resolve(mocks.areas as GeoArea[])
        }),
    )
    const button = within(list).getByRole('button', { name: /^Geplante Änderung ab .* verwerfen$/ })
    await userEvent.click(button)
    await waitFor(() => expect(mocks.discard).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(vi.mocked(fetchGeoAreas)).toHaveBeenCalled())
    expect(button).toBeDisabled()
    expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ title: 'Geplante Änderung verworfen.' }))
    finishReload()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Geplante Änderung verworfen.' })),
    )
  })

  it('offers planning a change only once the zone of the tasks is known', async () => {
    vi.mocked(fetchTaskSettings).mockImplementationOnce(() => new Promise(() => {}))
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    expect(screen.getByRole('menuitem', { name: 'Funktionen ändern' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: 'Änderung planen …' })).not.toBeInTheDocument()
  })

  it('offers planning a removal on a server that offers no feature', async () => {
    mocks.caps = capabilitiesWith([])
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Änderung planen …' }))
    const dialog = await screen.findByRole('dialog', { name: 'Änderung planen – Region A' })
    expect(within(dialog).getByRole('radio', { name: 'Gebiet entfernen' })).toBeInTheDocument()
  })

  it('names the area that keeps a shared map file', async () => {
    mocks.areas = [
      makeArea(),
      makeArea({
        id: 'region-b',
        label: 'Region B',
        sources: [{ id: 'region-a', state: 'present', source_timestamp: null, size_bytes: 724_000_000 }],
      }),
    ]
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    await userEvent.click(screen.getByRole('button', { name: 'Weitere Aktionen für Region A' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Entfernen' }))
    expect(screen.getByText(/Die Kartendatei bleibt, weil Region B sie nutzt\./)).toBeInTheDocument()
  })

  it('blocks adding and changing areas until the existing geodata is taken over', async () => {
    mocks.storage = { ...storage, adopted: false }
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByText('Vorhandene Geodaten werden übernommen')).toBeInTheDocument()
    expect(
      screen.getByText(/alle Geodaten-Laufwerke eingebunden hat \(osm, dem, routing, coverage, brouter\)/),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Region hinzufügen' })).toBeDisabled()
    expect(within(row('Region A')).getByRole('button', { name: 'Aktualisieren' })).toBeDisabled()
    expect(within(row('Region A')).getByRole('button', { name: 'Weitere Aktionen für Region A' })).toBeDisabled()
  })

  it('shows no takeover banner once the geodata is taken over', async () => {
    mocks.storage = { ...storage, adopted: true }
    render(<AdminDataSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: 'Region A' })
    expect(screen.queryByText('Vorhandene Geodaten werden übernommen')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Region hinzufügen' })).toBeEnabled()
  })

  describe('offline map and tile server sections', () => {
    it('shows the section "Offline-Karte" from the storage view and nothing on a server without it', async () => {
      mocks.storage = { ...storage, offline: makeOfflineStorage() }
      const { unmount } = render(<AdminDataSubTab />, { wrapper })
      const toggle = await screen.findByRole('button', { name: 'Offline-Karte' })
      expect(toggle).toHaveAttribute('aria-expanded', 'false')
      await userEvent.click(toggle)
      expect(await screen.findByText('die verwaltete Offline-Karte')).toBeInTheDocument()
      unmount()

      mocks.storage = storage
      render(<AdminDataSubTab />, { wrapper })
      await screen.findByRole('button', { name: 'Dienste' })
      expect(screen.queryByRole('button', { name: 'Offline-Karte' })).not.toBeInTheDocument()
    })

    it('shows the tile server status under "Dienste"', async () => {
      vi.stubGlobal(
        'fetch',
        vi.fn(
          async () =>
            new Response(JSON.stringify({ tiles: { waters: {} } }), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
        ),
      )
      mocks.caps = capabilitiesWith(['system_layers_vector'])
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Dienste' }))
      expect(await screen.findByRole('heading', { name: 'Vektorkachel-Server' })).toBeInTheDocument()
      expect(await screen.findByText('Tile-Quellen (1)')).toBeInTheDocument()
      vi.unstubAllGlobals()
    })
  })

  describe('updating an area with the offline map', () => {
    const offlinePart = {
      max_zoom: 13,
      bytes: 1_800_000_000,
      by_zoom: { '13': 1_800_000_000 },
      cells: 7,
      local_cells: 0,
      download_bytes: 1_500_000_000,
      seconds: 120,
      build: '20261207',
      basis: 'measured' as const,
    }
    const seams = {
      code: 'offline_seams',
      params: { area: 'region-a', build_date: '20261207', neighbour_dates: ['20261130'] },
    }
    const mapOnlyArea = () =>
      makeArea({
        features: ['offline_map'],
        offline_detail: 13,
        osm: { has_data: false, source_timestamp: null, generation: 0, last_import_failed: false },
        features_status: {
          offline_map: { state: 'ok', cells_present: 7, cells_empty: 0, cells_failed: 0, cells_total: 7 },
        },
      })

    it('shows the cells to download, their build and the seams before it starts', async () => {
      mocks.areas = [makeArea({ features: ['osm_data', 'offline_map'], offline_detail: 13 })]
      mocks.plan.mockImplementation(async () =>
        makePlan({
          areas: [{ ...emptyPlanArea('region-a'), basis: 'measured', offline: offlinePart }],
          warnings: [seams],
        }),
      )
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Aktualisieren' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText('Region A aktualisieren')).toBeInTheDocument()
      expect(
        within(dialog).getByText('Offline-Karte: 7 Zellen · Download 1,4 GB · aus Stand 07.12.2026'),
      ).toBeInTheDocument()
      expect(
        within(dialog).getByText(/Nachbarzellen bleiben bis zur nächsten Aktualisierung auf Stand 30\.11\.2026/),
      ).toBeInTheDocument()
      expect(within(dialog).getByText('Die übrige Offline-Karte bleibt auf ihrem Stand.')).toBeInTheDocument()
      expect(mocks.action).not.toHaveBeenCalled()
      await userEvent.click(within(dialog).getByRole('button', { name: 'Starten' }))
      await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', {}))
    })

    it('offers the action for a map-only area and refreshes only its offline map', async () => {
      mocks.areas = [mapOnlyArea()]
      mocks.plan.mockImplementation(async () =>
        makePlan({ areas: [{ ...emptyPlanArea('region-a'), basis: 'measured', offline: offlinePart }] }),
      )
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Aktualisieren' }))
      expect(mocks.plan).toHaveBeenCalledWith([{ op: 'refresh', id: 'region-a' }])
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText(/^Offline-Karte: 7 Zellen/)).toBeInTheDocument()
      await userEvent.click(within(dialog).getByRole('button', { name: 'Starten' }))
      await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', {}))
    })

    it('keeps the update of an area without offline work a single click', async () => {
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Aktualisieren' }))
      await waitFor(() => expect(mocks.action).toHaveBeenCalledWith('region-a', 'refresh', {}))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
  })

  it('names the functions this server does not offer', async () => {
    mocks.caps = capabilitiesWith(['osm_import', 'dem_correction', 'brouter_segment_download'])
    render(<AdminDataSubTab />, { wrapper })
    expect(
      await screen.findByText(
        /^Nicht angeboten auf diesem Server: Routenplanung mit Vorschlägen \(BadRouter\), Umgebungsdaten, Offline-Karte\./,
      ),
    ).toBeInTheDocument()
  })

  it('offers only BRouter on a server that offers nothing else', async () => {
    mocks.caps = capabilitiesWith(['brouter_segment_download'])
    mocks.areas = []
    render(<AdminDataSubTab />, { wrapper })
    expect(await screen.findByText(/Noch keine Gebiete/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Statistik' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Höhendaten-Details' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Region hinzufügen' }))
    expect(await screen.findByRole('checkbox', { name: /^Routenplanung \(BRouter\)/ })).toBeChecked()
    expect(screen.queryByRole('checkbox', { name: /^Kartendaten/ })).not.toBeInTheDocument()
  })
  describe('area requests of the users', () => {
    it('lists the open requests in their own section', async () => {
      mocks.requests = [makeAdminRequest({ note: 'For my tours' })]
      render(<AdminDataSubTab />, { wrapper })
      expect(await screen.findByRole('heading', { name: 'Anfragen von Nutzern' })).toBeInTheDocument()
      expect(await screen.findByText('Notiz: For my tours')).toBeInTheDocument()
      expect(screen.getByRole('switch', { name: 'Nutzer dürfen Gebiete anfragen' })).toBeInTheDocument()
    })

    it('opens the area dialog on the requested catalogue region and creates the area with the request id', async () => {
      mocks.catalog = CATALOG
      mocks.requests = [
        makeAdminRequest({
          kind: 'catalog',
          region_id: 'region-b',
          region_label: 'Region B',
          bbox: null,
          features: ['osm_data'],
          note: 'For my tours',
        }),
      ]
      mocks.create.mockImplementation(async () => makeArea({ id: 'region-b', label: 'Region B' }))
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByRole('heading', { name: 'Anfrage annehmen' })).toBeInTheDocument()
      expect(within(dialog).getByText('Anfrage von alex')).toBeInTheDocument()
      expect(within(dialog).getByText('Notiz: For my tours')).toBeInTheDocument()
      expect(await within(dialog).findByText('Angefragte Region: Region B')).toBeInTheDocument()
      const add = within(dialog).getByRole('button', { name: 'Gebiet anlegen und Anfrage annehmen' })
      await waitFor(() => expect(add).toBeEnabled(), { timeout: 3000 })
      await userEvent.click(add)
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
      expect(mocks.create.mock.calls[0][0]).toEqual(
        expect.objectContaining({
          kind: 'catalog',
          region_id: 'region-b',
          features: ['osm_data'],
          request_id: 'req-1',
        }),
      )
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    })

    it('opens the area a requested region is already, with the requested functions added', async () => {
      mocks.areas = [makeArea({ region_id: 'region-a' })]
      mocks.requests = [
        makeAdminRequest({
          kind: 'catalog',
          region_id: 'region-a',
          region_label: 'Region A',
          bbox: null,
          features: ['coverage'],
        }),
      ]
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Gebiet für die Anfrage von alex bearbeiten' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByRole('heading', { name: 'Anfrage annehmen' })).toBeInTheDocument()
      expect(within(dialog).getByText(/Die Region ist schon das Gebiet „Region A“/)).toBeInTheDocument()
      expect(within(dialog).getByRole('checkbox', { name: /^Umgebungsdaten/ })).toBeChecked()
      expect(within(dialog).getByRole('button', { name: 'Speichern und Anfrage annehmen' })).toBeInTheDocument()
    })

    it('opens a requested rectangle on the rectangle tab, cut to the allowed size and named as requested', async () => {
      mocks.requests = [
        makeAdminRequest({ bbox: { min_lon: 0, min_lat: 40, max_lon: 10, max_lat: 44 }, features: ['osm_data'] }),
      ]
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByRole('note')).toHaveTextContent(/^Der angefragte Ausschnitt ist größer/)
      expect(within(dialog).getByTestId('bbox-picker')).toBeInTheDocument()
      expect(within(dialog).queryByRole('tablist')).not.toBeInTheDocument()
    })

    it('opens nothing and says so when the requested rectangle cannot be an area', async () => {
      mocks.requests = [makeAdminRequest({ bbox: { min_lon: 10, min_lat: 46, max_lon: 10.01, max_lat: 46.01 } })]
      render(<AdminDataSubTab />, { wrapper })
      await userEvent.click(await screen.findByRole('button', { name: 'Anfrage von alex annehmen' }))
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title: expect.stringMatching(/^Der angefragte Ausschnitt ist für ein Gebiet nicht zulässig/),
        }),
      )
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    it('cannot approve while the existing geodata is being taken over', async () => {
      mocks.storage = { ...storage, adopted: false }
      mocks.requests = [makeAdminRequest()]
      render(<AdminDataSubTab />, { wrapper })
      await waitFor(() => expect(screen.getByRole('button', { name: 'Anfrage von alex annehmen' })).toBeDisabled())
    })
  })
})
