import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, it, expect, vi } from 'vitest'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import GearDetailPage from './GearDetailPage'
import { ApiError } from '@/api/client'
import type { Gear, GearComponent, ChainRotationGroup, BikeSetup, ComponentTypePreset } from '@/api/types'
import { noticeCounts } from '@/test/noticeCounts'
import {
  createServiceInterval,
  createChainRotation,
  fetchGear,
  fetchGearDetail,
  updateComponent,
  listServiceEvents,
  listServiceIntervals,
  getChainRotation,
  updateChainRotation,
  listBikeSetups,
  updateBikeSetup,
  updateGear,
  updateGearStatus,
  uploadGearDocument,
  uploadComponentDocument,
  listComponentDocuments,
  fetchGearDocuments,
  downloadGearDocumentBlob,
  createBikeSetup,
  activateBikeSetup,
  fetchComponentPresets,
  getGearCosts,
} from '@/api/gear'

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

const MOCK_COMPONENT: GearComponent = {
  id: 'c1',
  gear_id: 'g1',
  parent_component_id: null,
  name: 'Testkette',
  type: 'chain',
  brand: 'TestBrand',
  total_distance_m: 500,
  total_elevation_gain_m: 50,
  total_elevation_loss_m: 0,
  total_moving_time_s: 1800,
  total_time_s: 1800,
  total_activities: 0,
  is_retired: false,
  status: 'active',
}

const MOCK_GEAR: Gear = {
  id: 'g1',
  user_id: 'u1',
  name: 'Testrad',
  type: 'bike',
  total_distance_m: 1000,
  total_elevation_gain_m: 100,
  total_elevation_loss_m: 0,
  total_time_s: 3600,
  total_moving_time_s: 3600,
  total_activities: 5,
  is_retired: false,
  status: 'active',
  applicable_sport_predicates: [],
  created_at: '2024-01-01T00:00:00Z',
  components: [MOCK_COMPONENT],
}

vi.mock('@/api/gear', () => ({
  fetchGearDetail: vi.fn(() => Promise.resolve(MOCK_GEAR)),
  updateGear: vi.fn(),
  updateGearStatus: vi.fn(),
  createComponent: vi.fn(),
  updateComponent: vi.fn(),
  deleteComponent: vi.fn(),
  transferComponent: vi.fn(),
  getComponentHistory: vi.fn(() => Promise.resolve([])),
  fetchGear: vi.fn(() => Promise.resolve([])),
  getChainRotation: vi.fn(() => Promise.resolve(null)),
  createChainRotation: vi.fn(),
  updateChainRotation: vi.fn(() => Promise.resolve()),
  swapChain: vi.fn(),
  deleteChainRotation: vi.fn(),
  listServiceEvents: vi.fn(() => Promise.resolve([])),
  createServiceEvent: vi.fn(),
  deleteServiceEvent: vi.fn(),
  listServiceIntervals: vi.fn(() => Promise.resolve([])),
  createServiceInterval: vi.fn(),
  deleteServiceInterval: vi.fn(),
  fetchComponentPresets: vi.fn(() => Promise.resolve([])),
  listBikeSetups: vi.fn(() => Promise.resolve([])),
  createBikeSetup: vi.fn(),
  updateBikeSetup: vi.fn(),
  deleteBikeSetup: vi.fn(),
  activateBikeSetup: vi.fn(),
  fetchGearDocuments: vi.fn(() => Promise.resolve([])),
  uploadGearDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
  downloadGearDocumentBlob: vi.fn(),
  uploadComponentDocument: vi.fn(),
  listComponentDocuments: vi.fn(() => Promise.resolve([])),
  getGearCosts: vi.fn(() => Promise.resolve({ total_cost: 0, currency: 'EUR' })),
  getGearDocumentUrl: vi.fn(() => ''),
  getComponentDocumentUrl: vi.fn(() => ''),
}))

vi.mock('@/api/hardware', () => ({
  fetchDevices: vi.fn(() => Promise.resolve([])),
}))

vi.mock('@/lib/modal', () => ({
  useModal: vi.fn(() => ({ open: vi.fn(), close: vi.fn() })),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
  useCurrentUserId: () => mockWorkshop.user,
}))

// The workshop endpoint answers per account; accounts that keep their equipment
// history in the workshop ("activated") get the workshop tabs.
const mockWorkshop = vi.hoisted(() => ({
  user: 'owner-a',
  activated: {} as Record<string, boolean>,
  notices: {} as Record<string, unknown>,
  takeover: {} as Record<string, unknown>,
  // Merged or converted equipment: the workshop names its successor.
  redirects: {} as Record<string, { kind: 'gear' | 'part'; id: string }>,
  // Workshop reads that fail before answering again.
  failures: [] as ApiError[],
  requests: [] as { user: string; path: string }[],
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn((path: string) => {
    const user = mockWorkshop.user
    mockWorkshop.requests.push({ user, path })
    if (!path.startsWith('/gear/workshop')) return Promise.reject(new Error(`unexpected request ${path}`))
    const failure = mockWorkshop.failures.shift()
    if (failure) return Promise.reject(failure)
    const query = new URLSearchParams(path.split('?')[1] ?? '')
    const requested = query.get('gear') ?? ''
    const successor = mockWorkshop.redirects[requested]
    if (successor?.kind === 'gear') query.set('gear', successor.id)
    const view = {
      ...workshopView(query, !!mockWorkshop.activated[user], mockWorkshop.notices[user]),
      takeover: mockWorkshop.takeover[user],
    }
    if (!successor) return Promise.resolve(view)
    if (successor.kind === 'gear') return Promise.resolve({ ...view, redirectedFrom: requested })
    const { gear, ...rest } = view
    return Promise.resolve({
      ...rest,
      redirectedFrom: requested,
      view: 'part',
      part: { ...gear, target: { kind: 'part', id: successor.id }, typeKey: 'chain' },
    })
  }),
}))

vi.mock('@/components/GearDocumentSection', () => ({ default: () => null }))
vi.mock('@/components/gear/workshop/detail/EquipmentOverview', () => ({
  EquipmentOverview: () => <p>workshop overview body</p>,
}))
vi.mock('@/components/gear/workshop/detail/EquipmentComponents', () => ({
  EquipmentComponents: () => <p>workshop parts body</p>,
}))
vi.mock('@/components/gear/workshop/detail/EquipmentCare', () => ({
  EquipmentCare: () => <p>workshop care body</p>,
}))
vi.mock('@/components/gear/workshop/detail/EquipmentCosts', () => ({
  EquipmentCosts: () => <p>workshop costs body</p>,
}))
vi.mock('@/components/gear/workshop/history/HistoryPanel', () => ({
  HistoryPanel: () => <p>workshop history body</p>,
}))

function workshopView(query: URLSearchParams, activated: boolean, notices?: unknown) {
  const where = { state: 'active', free: false, active: true, reminders: true }
  const gearId = query.get('gear') ?? 'g1'
  return {
    revision: 'r1',
    zone: 'UTC',
    activated,
    now: '2026-03-02T10:00:00Z',
    asOf: '2026-03-02T10:00:00Z',
    range: {},
    view: query.get('view') ?? 'equipment',
    section: query.get('section') ?? 'items',
    mount: 'current',
    gear: {
      target: { kind: 'gear', id: gearId },
      name: 'Testrad',
      typeKey: 'bike',
      review: 'none',
      today: where,
      at: where,
      totals: { distance_m: { value: 1000 } },
      lifetime: {},
      notices,
    },
    items: [],
    positions: [],
    intervals: [],
    operations: [],
    evidence: [],
    proposals: null,
    conflicts: [],
    legacyConflicts: [],
    rotations: [],
    counts: {},
  }
}

function LocationProbe() {
  const location = useLocation()
  return (
    <>
      <output data-testid="location">{location.search}</output>
      <output data-testid="pathname">{location.pathname}</output>
    </>
  )
}

function renderPage(
  initialPath = '/gear/g1',
  client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } }),
) {
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialPath]}>
        <Routes>
          <Route path="/gear/:id" element={<GearDetailPage />} />
          <Route path="/gear" element={<p>workshop overview page</p>} />
        </Routes>
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>
  )
  const result = render(tree())
  return { client, ...result, rerenderPage: () => result.rerender(tree()) }
}

function componentPresetFixture(overrides: Partial<ComponentTypePreset> = {}): ComponentTypePreset {
  return {
    id: 'preset-1',
    name: 'Kette',
    type: 'Kette',
    category: 'drivetrain',
    gear_type: 'bike',
    ...overrides,
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  mockWorkshop.user = 'owner-a'
  mockWorkshop.activated = {}
  mockWorkshop.notices = {}
  mockWorkshop.takeover = {}
  mockWorkshop.redirects = {}
  mockWorkshop.failures = []
  mockWorkshop.requests = []
  mockUserPrefs.locale = 'de'
  mockUserPrefs.units = 'metric'
  vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
  vi.mocked(fetchGear).mockResolvedValue([])
  vi.mocked(listServiceEvents).mockResolvedValue([])
  vi.mocked(listServiceIntervals).mockResolvedValue([])
  vi.mocked(getChainRotation).mockResolvedValue(null)
  vi.mocked(listBikeSetups).mockResolvedValue([])
  vi.mocked(fetchComponentPresets).mockResolvedValue([])
})

describe('GearDetailPage tabs', () => {
  beforeEach(() => {
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    vi.mocked(fetchGear).mockResolvedValue([])
    vi.mocked(listServiceEvents).mockResolvedValue([])
    vi.mocked(listServiceIntervals).mockResolvedValue([])
    vi.mocked(getChainRotation).mockResolvedValue(null)
    vi.mocked(listBikeSetups).mockResolvedValue([])
    vi.mocked(fetchComponentPresets).mockResolvedValue([])
  })

  it('drops a total once it covers several currencies or cannot be refreshed', async () => {
    const total = { gear_id: 'g1', user_id: 'owner', name: 'Testrad', total_cost: 100, currency: 'EUR' }
    vi.mocked(getGearCosts).mockResolvedValueOnce(total)
    const { client } = renderPage()
    expect(await screen.findByText(/^100,00\s€$/)).toBeInTheDocument()
    vi.mocked(getGearCosts).mockResolvedValueOnce('mixedCurrencies')
    await client.invalidateQueries({ queryKey: ['gear-costs'] })
    expect(await screen.findByText(/mehreren Währungen/)).toBeInTheDocument()
    expect(screen.queryByText(/^100,00\s€$/)).toBeNull()

    vi.mocked(getGearCosts).mockResolvedValueOnce(total)
    await client.invalidateQueries({ queryKey: ['gear-costs'] })
    expect(await screen.findByText(/^100,00\s€$/)).toBeInTheDocument()
    vi.mocked(getGearCosts).mockRejectedValueOnce(new Error('offline'))
    await client.invalidateQueries({ queryKey: ['gear-costs'] })
    await waitFor(() => expect(screen.queryByText(/^100,00\s€$/)).toBeNull())
  })

  it('updates the cached gear and status badge after changing status', async () => {
    const user = userEvent.setup()
    const stored = { ...MOCK_GEAR, status: 'stored' as const }
    vi.mocked(updateGearStatus).mockResolvedValueOnce(stored)
    const { client } = renderPage()

    await user.click(await screen.findByRole('button', { name: 'Status ändern' }))
    await user.click(screen.getByRole('button', { name: 'Einlagern' }))

    expect(await screen.findByText('Eingelagert')).toBeInTheDocument()
    expect(updateGearStatus).toHaveBeenCalledWith('g1', 'stored')
    expect(client.getQueryData(['gear-detail', 'g1'])).toEqual(stored)
  })

  it('uploads photos and refreshes the correct gallery for gear and components', async () => {
    const user = userEvent.setup()
    const file = new File(['photo'], 'photo.jpg', { type: 'image/jpeg' })
    const { client } = renderPage()
    const invalidate = vi.spyOn(client, 'invalidateQueries')

    await user.upload(await screen.findByLabelText('+ Foto hinzufügen'), file)
    await waitFor(() => expect(fetchGearDocuments).toHaveBeenCalledTimes(2))
    // The page header and the lists show the photo the workshop rows name.
    expect(invalidate).toHaveBeenCalledWith({ queryKey: expect.arrayContaining(['workshop']) })
    expect(uploadGearDocument).toHaveBeenCalledWith('g1', file)
    expect(uploadComponentDocument).not.toHaveBeenCalled()

    await user.click(screen.getByRole('tab', { name: 'Teile' }))
    await user.click(await screen.findByRole('button', { name: /Testkette/ }))
    await user.upload(await screen.findByLabelText('+ Foto'), file)
    await waitFor(() => expect(listComponentDocuments).toHaveBeenCalledTimes(2))
    expect(uploadComponentDocument).toHaveBeenCalledWith('c1', file)
    expect(uploadGearDocument).toHaveBeenCalledTimes(1)
  })

  it('releases image URLs when a download finishes after leaving the page', async () => {
    const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    let finishDownload!: (url: string) => void
    const download = new Promise<string>(resolve => {
      finishDownload = resolve
    })
    vi.mocked(downloadGearDocumentBlob).mockReturnValueOnce(download)
    vi.mocked(fetchGearDocuments).mockResolvedValueOnce([
      {
        id: 'photo-1',
        gear_id: 'g1',
        component_id: null,
        service_event_id: null,
        doc_type: 'photo',
        title: null,
        original_filename: 'photo.jpg',
        content_type: 'image/jpeg',
        file_size_bytes: 10,
        created_at: '2024-01-01T00:00:00Z',
      },
    ])

    try {
      const { unmount } = renderPage()
      await waitFor(() => expect(downloadGearDocumentBlob).toHaveBeenCalledWith('photo-1', 'card'))
      unmount()
      finishDownload('blob:late-photo')
      await waitFor(() => expect(revoke).toHaveBeenCalledWith('blob:late-photo'))
    } finally {
      revoke.mockRestore()
    }
  })

  it('TestDefaultTabIsStammdatenWithNoURLParam', async () => {
    renderPage('/gear/g1')
    // The tab bar must be rendered with the default tab active.
    const stammdaten = await screen.findByRole('tab', { name: 'Stammdaten' })
    expect(stammdaten).toBeInTheDocument()
    expect(stammdaten).toHaveAttribute('data-state', 'active')
  })

  it('TestURLParamSportSelectsSportTab', async () => {
    renderPage('/gear/g1?tab=sports')
    const sportTab = await screen.findByRole('tab', { name: 'Sportarten' })
    expect(sportTab).toHaveAttribute('data-state', 'active')
  })

  it('TestSwitchingTabUpdatesURLParam', async () => {
    const user = userEvent.setup()
    renderPage('/gear/g1')
    const sportTab = await screen.findByRole('tab', { name: 'Sportarten' })
    // Before clicking, the sports tab is not active.
    expect(sportTab).not.toHaveAttribute('data-state', 'active')

    await user.click(sportTab)

    // After clicking, the sports tab becomes active.
    await waitFor(() => {
      expect(screen.getByRole('tab', { name: 'Sportarten' })).toHaveAttribute('data-state', 'active')
    })
    // Stammdaten is no longer active.
    expect(screen.getByRole('tab', { name: 'Stammdaten' })).not.toHaveAttribute('data-state', 'active')
  })

  it('TestComponentsTabShowsEditableListWithoutFlatHierarchy', async () => {
    // Flat component lists should not be duplicated by the read-only hierarchy.
    // The editable CRUD list is the primary surface.
    renderPage('/gear/g1?tab=components')

    expect(await screen.findByTestId('components-crud')).toBeInTheDocument()

    expect(screen.getAllByTestId('components-crud')).toHaveLength(1)
    expect(screen.queryByTestId('components-hierarchy')).not.toBeInTheDocument()
  })

  it('TestComponentsTabShowsEditableComponentsWithoutChainRotationOrSetups', async () => {
    renderPage('/gear/g1?tab=components')

    expect(await screen.findByRole('heading', { name: 'Teile' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Kettenrotation' })).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Setups' })).not.toBeInTheDocument()
  })

  it('uses a generic label for unknown component status values', async () => {
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      components: [
        {
          ...MOCK_COMPONENT,
          status: 'backend_private_component_status' as GearComponent['status'],
        },
      ],
    })

    renderPage('/gear/g1?tab=components')

    expect(await screen.findByText('Testkette')).toBeInTheDocument()
    expect(screen.getByText('Unbekannter Status')).toBeInTheDocument()
    expect(screen.queryByText('backend_private_component_status')).not.toBeInTheDocument()
  })

  it('TestWearTabShowsChainRotation', async () => {
    renderPage('/gear/g1?tab=wear')

    expect(await screen.findByRole('heading', { name: 'Kettenrotation' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Gesamtnutzung' })).toBeInTheDocument()
  })

  it('TestComponentsTabShowsHierarchyAfterEditableListOnlyForNestedComponents', async () => {
    const childComponent: GearComponent = {
      ...MOCK_COMPONENT,
      id: 'c-child',
      parent_component_id: 'c1',
      name: 'Kettenblatt',
      type: 'bike.chainring',
    }
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      components: [MOCK_COMPONENT, childComponent],
    })

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')
    const hierarchySection = screen.getByTestId('components-hierarchy')

    expect(screen.getAllByTestId('components-hierarchy')).toHaveLength(1)
    expect(screen.getAllByTestId('components-crud')).toHaveLength(1)
    expect(Boolean(crudSection.compareDocumentPosition(hierarchySection) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true)
  })

  it('TestSetupsUrlFallsBackToComponentsForNonBikeGear', async () => {
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      type: 'shoes.running',
      scope: 'shoes',
      components: [],
    })

    renderPage('/gear/g1?tab=setups')

    expect(await screen.findByTestId('components-crud')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Teile' })).toHaveAttribute('data-state', 'active')
    expect(screen.queryByRole('tab', { name: 'Setups' })).not.toBeInTheDocument()
  })

  it('TestComponentEditViaCRUDUpdatesEditableList', async () => {
    // Regression anchor: ComponentsList reads from gear.components. After an
    // edit triggers invalidateQueries, the refetch must update the visible row.
    const user = userEvent.setup()

    const renamedComponent: GearComponent = { ...MOCK_COMPONENT, name: 'Neue Kette' }
    const updatedGear: Gear = { ...MOCK_GEAR, components: [renamedComponent] }

    // First call returns original data; second call (after invalidation) returns updated.
    vi.mocked(fetchGearDetail).mockResolvedValueOnce(MOCK_GEAR).mockResolvedValueOnce(updatedGear)
    vi.mocked(updateComponent).mockResolvedValueOnce(renamedComponent as any)

    renderPage('/gear/g1?tab=components')

    // Wait for the editable list to show original component name.
    await waitFor(() => {
      expect(screen.getByTestId('components-crud')).toHaveTextContent('Testkette')
    })

    // Click "Bearbeiten" in the CRUD section to open the edit form.
    // Scope to the CRUD section to avoid ambiguity with other edit controls.
    const crudSection = screen.getByTestId('components-crud')
    const editButton = within(crudSection).getByRole('button', { name: 'Bearbeiten' })
    await user.click(editButton)

    // Clear the name field and type new name.
    const nameInput = screen.getByPlaceholderText('Name')
    await user.clear(nameInput)
    await user.type(nameInput, 'Neue Kette')

    // Submit the form.
    const saveButton = screen.getByRole('button', { name: 'Speichern' })
    await user.click(saveButton)

    // After refetch, the editable list must reflect the new name.
    await waitFor(() => {
      expect(screen.getByTestId('components-crud')).toHaveTextContent('Neue Kette')
    })
  })

  it('TestDetailStatsUseUserUnitPreferenceForDistanceAndElevation', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      total_distance_m: 3218.688,
      total_elevation_gain_m: 100,
      total_elevation_loss_m: 50,
      components: [],
    })

    renderPage('/gear/g1')

    expect(await screen.findByText('Testrad')).toBeInTheDocument()
    expect(screen.getByText('2.0 mi')).toBeInTheDocument()
    expect(screen.getByText('+328 ft')).toBeInTheDocument()
    expect(screen.getByText('−164 ft')).toBeInTheDocument()
    expect(screen.queryByText('3.22 km')).not.toBeInTheDocument()
    expect(screen.queryByText('+100 m')).not.toBeInTheDocument()
  })

  it('TestComponentSummaryUsesUserUnitPreferenceForDistanceAndElevation', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      components: [
        {
          ...MOCK_COMPONENT,
          total_distance_m: 1609.344,
          total_elevation_gain_m: 25,
          total_elevation_loss_m: 10,
        },
      ],
    })

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')
    expect(within(crudSection).getByText('1.0 mi')).toBeInTheDocument()
    expect(within(crudSection).getByText('+82 ft')).toBeInTheDocument()
    expect(within(crudSection).getByText('−33 ft')).toBeInTheDocument()
    expect(within(crudSection).queryByText('1 km')).not.toBeInTheDocument()
    expect(within(crudSection).queryByText('+25 m')).not.toBeInTheDocument()
  })

  it('TestComponentFormFiltersGearTypePresetsAndUsesNeutralPlaceholders', async () => {
    const user = userEvent.setup()
    const shoeGear: Gear = {
      ...MOCK_GEAR,
      name: 'Alpha RUN-Komfort 2011',
      type: 'shoes.running',
      scope: 'shoes',
      components: [],
    }
    vi.mocked(fetchGearDetail).mockResolvedValue(shoeGear)
    vi.mocked(fetchComponentPresets).mockResolvedValue([
      componentPresetFixture({ id: 'bad', name: 'Laufschuhe', category: 'schuhe', gear_type: 'shoes' }),
    ])

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')
    await user.click(within(crudSection).getByRole('button', { name: 'Hinzufügen' }))

    await waitFor(() => {
      expect(fetchComponentPresets).toHaveBeenCalledWith('shoes.running')
    })
    expect(within(crudSection).queryByText('Vorlage')).not.toBeInTheDocument()
    expect(within(crudSection).getByPlaceholderText('Typ *')).toBeInTheDocument()
    expect(within(crudSection).queryByPlaceholderText(/Kette|Reifen/)).not.toBeInTheDocument()
  })
})

describe('ServiceEventsPanel status gate', () => {
  const RETIRED_COMPONENT: GearComponent = {
    ...MOCK_COMPONENT,
    id: 'c2',
    name: 'Alte Kette',
    status: 'retired',
    is_retired: true,
  }

  it('TestServiceButtonsHiddenForRetiredComponent', async () => {
    const user = userEvent.setup()

    const gearWithBoth: Gear = { ...MOCK_GEAR, components: [MOCK_COMPONENT, RETIRED_COMPONENT] }
    vi.mocked(fetchGearDetail).mockResolvedValue(gearWithBoth)
    vi.mocked(listServiceEvents).mockResolvedValue([])
    vi.mocked(listServiceIntervals).mockResolvedValue([])

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')

    // Open service panel for the active component
    const serviceButtons = within(crudSection).getAllByRole('button', { name: 'Service' })
    expect(serviceButtons).toHaveLength(2)

    // First button belongs to the active component (c1 rendered first)
    await user.click(serviceButtons[0])
    await waitFor(() => {
      expect(within(crudSection).getByRole('button', { name: '+ Intervall' })).toBeInTheDocument()
      expect(within(crudSection).getByRole('button', { name: '+ Service' })).toBeInTheDocument()
    })

    // Close active panel, open retired component panel
    await user.click(serviceButtons[0])
    await user.click(serviceButtons[1])

    // Give panel time to mount
    await waitFor(() => {
      // Read-only content renders (the "Service-Historie" heading is always shown)
      expect(within(crudSection).getByText('Service-Historie')).toBeInTheDocument()
    })

    // Create buttons must NOT be present for the retired component
    expect(within(crudSection).queryByRole('button', { name: '+ Intervall' })).not.toBeInTheDocument()
    expect(within(crudSection).queryByRole('button', { name: '+ Service' })).not.toBeInTheDocument()
  })

  it('TestServiceIntervalValueUsesVisibleDisplayUnits', async () => {
    const user = userEvent.setup()
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    vi.mocked(listServiceEvents).mockResolvedValue([])
    vi.mocked(listServiceIntervals).mockResolvedValue([])

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')
    await user.click(within(crudSection).getByRole('button', { name: 'Service' }))
    await user.click(within(crudSection).getByRole('button', { name: '+ Intervall' }))

    expect(within(crudSection).getByText('Wert (h)')).toBeInTheDocument()
    await user.selectOptions(within(crudSection).getByLabelText('Metrik'), 'distance_m')
    expect(within(crudSection).getByText('Wert (mi)')).toBeInTheDocument()

    await user.type(within(crudSection).getByLabelText('Wert (mi)'), '1')
    await user.click(within(crudSection).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => {
      expect(createServiceInterval).toHaveBeenCalledWith(
        'c1',
        expect.objectContaining({
          metric_key: 'distance_m',
          interval_value: 1609.344,
        }),
      )
    })
  })
})

describe('Component transfer', () => {
  it('TestTransferTargetsAreFilteredToCompatibleGearScope', async () => {
    const user = userEvent.setup()
    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    vi.mocked(fetchGear).mockResolvedValue([
      { ...MOCK_GEAR, id: 'bike-2', name: 'Zielrad', type: 'bike.mtb.enduro', scope: 'bike' },
      { ...MOCK_GEAR, id: 'legacy-ebike', name: 'Legacy E-Bike', type: 'e_bike', scope: undefined },
      { ...MOCK_GEAR, id: 'shoe-1', name: 'Laufschuh', type: 'shoes.running', scope: 'shoes' },
    ])

    renderPage('/gear/g1?tab=components')

    const crudSection = await screen.findByTestId('components-crud')
    await user.click(within(crudSection).getByRole('button', { name: 'Übertragen' }))

    const select = within(crudSection).getByDisplayValue('Zielausrüstung wählen...')
    expect(
      within(select).getByRole('option', { name: 'Zielrad (Fahrrad / Mountainbike / Enduro)' }),
    ).toBeInTheDocument()
    expect(within(select).getByRole('option', { name: 'Legacy E-Bike (E-Bike)' })).toBeInTheDocument()
    expect(within(select).queryByRole('option', { name: 'Laufschuh (Schuhe / Laufschuhe)' })).not.toBeInTheDocument()
  })
})

describe('ChainRotation edit form', () => {
  const MOCK_ROTATION: ChainRotationGroup = {
    id: 'rot1',
    gear_id: 'g1',
    name: 'Kettenrotation',
    swap_interval_metric_key: 'distance_m',
    swap_interval_value: 500000,
    members: [],
    created_at: '2024-01-01T00:00:00Z',
  }

  const UPDATED_ROTATION: ChainRotationGroup = {
    ...MOCK_ROTATION,
    swap_interval_metric_key: 'elevation_gain_m',
    swap_interval_value: 5000,
  }

  it('TestChainRotationEditMetricRoundTrip', async () => {
    const user = userEvent.setup()

    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    // First call returns original rotation; after updateChainRotation + invalidation, second call returns updated.
    vi.mocked(getChainRotation).mockResolvedValueOnce(MOCK_ROTATION).mockResolvedValueOnce(UPDATED_ROTATION)
    vi.mocked(updateChainRotation).mockResolvedValue(undefined as any)

    renderPage('/gear/g1?tab=wear')

    // Wait for the chain rotation section to display the initial swap interval.
    await waitFor(() => {
      expect(screen.getByText(/Wechsel alle/)).toBeInTheDocument()
    })
    // Initial display shows 500 km (500000 m / 1000).
    expect(screen.getByText(/Wechsel alle 500/)).toBeInTheDocument()

    // Open the edit form via the pencil button.
    const editBtn = screen.getByRole('button', { name: 'Rotationsintervall bearbeiten' })
    await user.click(editBtn)

    // The edit form must be visible with a Metrik select and a value input.
    const metrikSelect = screen.getByRole('combobox', { name: /Metrik/i })
    // Change metric from distance to elevation_gain_m.
    await user.selectOptions(metrikSelect, 'elevation_gain_m')

    // Clear the interval value and enter 5000 (metres of climb).
    const valueInput = screen.getByRole('spinbutton')
    await user.clear(valueInput)
    await user.type(valueInput, '5000')

    // Submit.
    const saveButton = screen.getByRole('button', { name: 'Speichern' })
    await user.click(saveButton)

    // updateChainRotation must have been called with the correct base-unit values.
    // name is always included (R2-2: backend accepts and trims the name field).
    expect(updateChainRotation).toHaveBeenCalledWith('rot1', {
      name: 'Kettenrotation',
      swap_interval_metric_key: 'elevation_gain_m',
      swap_interval_value: 5000,
    })

    // After the mutation succeeds and the query refetches, the UI must display
    // the new metric (elevation_gain_m shows "5000 m").
    await waitFor(() => {
      expect(screen.getByText(/Wechsel alle 5\.000 m/)).toBeInTheDocument()
    })
  })

  it('shows a rotation without an interval as such and never saves one that nobody entered', async () => {
    const user = userEvent.setup()
    vi.mocked(getChainRotation).mockResolvedValue({
      ...MOCK_ROTATION,
      swap_interval_metric_key: undefined,
      swap_interval_value: undefined,
    })
    vi.mocked(updateChainRotation).mockResolvedValue(undefined as any)

    renderPage('/gear/g1?tab=wear')

    expect(await screen.findByText('Kein Wechselintervall festgelegt')).toBeInTheDocument()
    expect(screen.queryByText(/500/)).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Rotationsintervall bearbeiten' }))
    expect(screen.getByRole('spinbutton')).toHaveValue(null)
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(updateChainRotation).toHaveBeenCalledWith('rot1', { name: 'Kettenrotation' })
  })

  it('TestChainRotationCreateUsesVisibleDisplayUnits', async () => {
    const user = userEvent.setup()
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    const secondChain: GearComponent = { ...MOCK_COMPONENT, id: 'c2', name: 'Reserve chain' }
    vi.mocked(fetchGearDetail).mockResolvedValue({ ...MOCK_GEAR, components: [MOCK_COMPONENT, secondChain] })
    vi.mocked(getChainRotation).mockResolvedValue(null)
    vi.mocked(createChainRotation).mockResolvedValue({} as ChainRotationGroup)

    renderPage('/gear/g1?tab=wear')

    await user.click(await screen.findByRole('button', { name: 'Rotation anlegen' }))
    expect(screen.getByText('Wechselintervall (mi)')).toBeInTheDocument()

    const intervalInput = screen.getByRole('spinbutton')
    await user.clear(intervalInput)
    await user.type(intervalInput, '1')
    await user.click(screen.getByRole('checkbox', { name: /Testkette/ }))
    await user.click(screen.getByRole('checkbox', { name: /Reserve chain/ }))
    await user.click(screen.getByRole('button', { name: 'Rotation anlegen' }))

    await waitFor(() => {
      expect(createChainRotation).toHaveBeenCalledWith(
        'g1',
        expect.objectContaining({
          swap_interval_metric_key: 'distance_m',
          swap_interval_value: 1609.344,
          component_ids: ['c1', 'c2'],
        }),
      )
    })
  })

  it('TestChainRotationEditNameSentWithSave', async () => {
    // R2-2: editing the rotation name must include the new name in the PATCH payload.
    const user = userEvent.setup()

    const rotationWithNewName: ChainRotationGroup = { ...MOCK_ROTATION, name: 'Neue Bezeichnung' }
    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    vi.mocked(getChainRotation).mockResolvedValueOnce(MOCK_ROTATION).mockResolvedValueOnce(rotationWithNewName)
    vi.mocked(updateChainRotation).mockResolvedValue(undefined as any)

    renderPage('/gear/g1?tab=wear')

    await waitFor(() => {
      expect(screen.getByText(/Wechsel alle/)).toBeInTheDocument()
    })

    // Open edit form.
    const editBtn = screen.getByRole('button', { name: 'Rotationsintervall bearbeiten' })
    await user.click(editBtn)

    // Find the Bezeichnung input and change the name.
    const nameInput = screen.getByDisplayValue('Kettenrotation')
    await user.clear(nameInput)
    await user.type(nameInput, 'Neue Bezeichnung')

    // Submit.
    const saveButton = screen.getByRole('button', { name: 'Speichern' })
    await user.click(saveButton)

    // The new name must appear in the PATCH payload.
    expect(updateChainRotation).toHaveBeenCalledWith(
      'rot1',
      expect.objectContaining({
        name: 'Neue Bezeichnung',
      }),
    )

    // UI must reflect the new name after refetch.
    await waitFor(() => {
      expect(screen.getByText('Neue Bezeichnung')).toBeInTheDocument()
    })
  })

  it('TestChainRotationSaveDisabledWhenNameEmpty', async () => {
    // R2-2: Save button must be disabled when the rotation name is cleared.
    const user = userEvent.setup()

    vi.mocked(fetchGearDetail).mockResolvedValue(MOCK_GEAR)
    vi.mocked(getChainRotation).mockResolvedValue(MOCK_ROTATION)
    vi.mocked(updateChainRotation).mockResolvedValue(undefined as any)

    renderPage('/gear/g1?tab=wear')

    await waitFor(() => {
      expect(screen.getByText(/Wechsel alle/)).toBeInTheDocument()
    })

    const editBtn = screen.getByRole('button', { name: 'Rotationsintervall bearbeiten' })
    await user.click(editBtn)

    // Clear the name field.
    const nameInput = screen.getByDisplayValue('Kettenrotation')
    await user.clear(nameInput)

    // Save button must be disabled.
    const saveButton = screen.getByRole('button', { name: 'Speichern' })
    expect(saveButton).toBeDisabled()

    expect(updateChainRotation).not.toHaveBeenCalled()
  })
})

// --- BikeSetups Dropdown-Header tests ---

const MOCK_SETUP_1: BikeSetup = {
  id: 's1',
  gear_id: 'g1',
  name: 'Trail Setup',
  is_active: true,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
}

const MOCK_SETUP_2: BikeSetup = {
  id: 's2',
  gear_id: 'g1',
  name: 'Bikepark Setup',
  is_active: false,
  created_at: '2024-01-02T00:00:00Z',
  updated_at: '2024-01-02T00:00:00Z',
}

const MOCK_SETUP_WITH_SNAPSHOT: BikeSetup = {
  id: 's3',
  gear_id: 'g1',
  name: 'Setup mit Snapshot',
  is_active: false,
  component_snapshot: {
    version: 1,
    captured_at: '2024-01-03T00:00:00Z',
    components: [
      { id: 'c1', name: 'Testkette', type: 'chain', status: 'active', brand: 'TestBrand', model: null },
      { id: 'c2', name: 'Federgabel', type: 'fork', status: 'active', brand: null, model: null },
    ],
  },
  created_at: '2024-01-03T00:00:00Z',
  updated_at: '2024-01-03T00:00:00Z',
}

describe('BikeSetupsSection — Setup tab', () => {
  it('TestBikeSetupsRenderForScopedBikeLeafType', async () => {
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      type: 'bike.mtb.enduro',
      scope: 'bike',
    })
    vi.mocked(listBikeSetups).mockResolvedValue([])

    renderPage('/gear/g1?tab=setups')

    expect(await screen.findByRole('heading', { name: 'Setups' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Setups' })).toHaveAttribute('data-state', 'active')
    expect(await screen.findByText('Noch keine Setups vorhanden.')).toBeInTheDocument()
  })

  it('TestBikeSetupDropdownSwitchesSelectedSetup', async () => {
    // Render with 2 setups; select the inactive one via the dropdown.
    const user = userEvent.setup()
    vi.mocked(listBikeSetups).mockResolvedValue([MOCK_SETUP_1, MOCK_SETUP_2])

    renderPage('/gear/g1?tab=setups')

    // Wait for the setup selector dropdown to be present.
    const dropdown = await screen.findByRole('combobox', { name: /Setup auswählen/i })
    expect(dropdown).toBeInTheDocument()

    // Initially the active setup (s1 / Trail Setup) is shown.
    expect((dropdown as HTMLSelectElement).value).toBe('s1')

    // Switch to Bikepark Setup.
    await user.selectOptions(dropdown, 's2')

    // Detail panel must now show the second setup's name.
    // Use getAllByText because the name appears both in the <option> and the detail span.
    await waitFor(() => {
      const matches = screen.getAllByText('Bikepark Setup')
      expect(matches.length).toBeGreaterThanOrEqual(1)
    })
  })

  it('keeps collapsed fields and converts legacy pressure when saving an existing setup', async () => {
    const user = userEvent.setup()
    const setup = {
      ...MOCK_SETUP_1,
      suspension_front: { travel_mm: 120, lsr: 0 },
      suspension_rear: { travel_mm: 100, flipchip_position: 'high' },
      tires: { front_pressure_psi: 29, rear_pressure_bar: 1.8, rear_pressure_psi: 29, front_width_mm: 57 },
      brakes: { front_pad_type: ' resin ', rear_rotor_mm: 180 },
      drivetrain: { chainring: 32, cassette: '10-52T' },
    }
    vi.mocked(listBikeSetups).mockResolvedValue([setup])
    vi.mocked(updateBikeSetup).mockResolvedValueOnce(setup)
    renderPage('/gear/g1?tab=setups')

    const tab = await screen.findByRole('tabpanel', { name: 'Setups' })
    await user.click(await within(tab).findByRole('button', { name: 'Bearbeiten' }))
    await user.click(within(tab).getByRole('button', { name: 'Reifen' }))
    const pressure = within(tab).getByLabelText('Vorne: Druck (bar)')
    expect(pressure).toHaveValue('2')
    await user.clear(pressure)
    await user.type(pressure, '1.9')
    const width = within(tab).getByLabelText('Vorne: Breite (in)')
    await user.clear(width)
    await user.type(width, '2.25')
    await user.click(within(tab).getByRole('button', { name: 'Reifen' }))
    await user.click(within(tab).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(updateBikeSetup).toHaveBeenCalledWith(
        's1',
        expect.objectContaining({
          suspension_front: setup.suspension_front,
          suspension_rear: setup.suspension_rear,
          tires: { front_pressure_bar: 1.9, rear_pressure_bar: 1.8, front_width_in: 2.25 },
          contact_points: null,
          brakes: { front_pad_type: 'resin', rear_rotor_mm: 180 },
          drivetrain: setup.drivetrain,
        }),
      ),
    )
  })

  it('records rate and preload of a coil spring instead of a pressure', async () => {
    const user = userEvent.setup()
    const setup = {
      ...MOCK_SETUP_1,
      suspension_front: { travel_mm: 150, pressure_psi: 65 },
      suspension_rear: { travel_mm: 140, pressure_psi: 180, lsr: 6 },
    }
    vi.mocked(listBikeSetups).mockResolvedValue([setup])
    vi.mocked(updateBikeSetup).mockResolvedValueOnce(setup)
    renderPage('/gear/g1?tab=setups')

    const tab = await screen.findByRole('tabpanel', { name: 'Setups' })
    await user.click(await within(tab).findByRole('button', { name: 'Bearbeiten' }))
    await user.click(within(tab).getByRole('button', { name: 'Hintere Federung' }))
    expect(within(tab).getByLabelText('Druck (psi)')).toHaveValue('180')
    await user.selectOptions(within(tab).getByLabelText('Federart'), 'coil')
    expect(within(tab).queryByLabelText('Druck (psi)')).not.toBeInTheDocument()
    await user.type(within(tab).getByLabelText('Federrate'), '450')
    await user.type(within(tab).getByLabelText('Vorspannung (Umdrehungen)'), '1,5')
    await user.selectOptions(within(tab).getByLabelText('Einheit'), 'n_per_mm')
    expect(within(tab).getByLabelText('Federrate')).toHaveValue('78,81')
    await user.selectOptions(within(tab).getByLabelText('Einheit'), 'lb_per_in')
    await user.click(within(tab).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(updateBikeSetup).toHaveBeenCalledOnce())
    const payload = vi.mocked(updateBikeSetup).mock.calls[0][1]
    expect(payload.suspension_front).toEqual(setup.suspension_front)
    expect(payload.suspension_rear).toEqual({
      spring_type: 'coil',
      travel_mm: 140,
      spring_rate: 450,
      spring_rate_unit: 'lb_per_in',
      preload_turns: 1.5,
      lsr: 6,
    })
  })

  it('keeps the original tire width unit when the setup refreshes during editing', async () => {
    const user = userEvent.setup()
    const setup = { ...MOCK_SETUP_1, tires: { front_width_mm: 57 } }
    vi.mocked(listBikeSetups).mockResolvedValue([setup])
    vi.mocked(updateBikeSetup).mockResolvedValueOnce(setup)
    const { client } = renderPage('/gear/g1?tab=setups')

    const tab = await screen.findByRole('tabpanel', { name: 'Setups' })
    await user.click(await within(tab).findByRole('button', { name: 'Bearbeiten' }))
    client.setQueryData(['bike-setups', 'g1'], [{ ...setup, name: 'Updated setup', tires: { front_width_in: 2.25 } }])
    await within(tab).findByRole('option', { name: /Updated setup/ })
    await user.click(within(tab).getByRole('button', { name: 'Speichern' }))

    await waitFor(() => expect(updateBikeSetup).toHaveBeenCalledOnce())
    expect(vi.mocked(updateBikeSetup).mock.calls[0][1].tires).toEqual({ front_width_mm: 57 })
  })

  it.each([false, true])(
    'keeps legacy tire data and only requests a snapshot when selected (capture %s)',
    async recapture => {
      const user = userEvent.setup()
      const setup = {
        ...MOCK_SETUP_WITH_SNAPSHOT,
        tires: { front_width_mm: 57, rear_width_mm: 2.4, front_pressure_psi: null, rear_pressure_psi: '' },
      }
      vi.mocked(listBikeSetups).mockResolvedValue([setup])
      vi.mocked(updateBikeSetup).mockResolvedValueOnce(setup)
      renderPage('/gear/g1?tab=setups')

      const tab = await screen.findByRole('tabpanel', { name: 'Setups' })
      await user.click(await within(tab).findByRole('button', { name: 'Bearbeiten' }))
      if (recapture) await user.click(within(tab).getByRole('checkbox', { name: /Montierte Teile festhalten/ }))
      await user.click(within(tab).getByRole('button', { name: 'Speichern' }))

      await waitFor(() => expect(updateBikeSetup).toHaveBeenCalledOnce())
      const [id, payload] = vi.mocked(updateBikeSetup).mock.calls[0]
      expect(id).toBe(setup.id)
      if (recapture) expect(payload.capture_components).toBe(true)
      else expect(payload).not.toHaveProperty('capture_components')
      expect(payload.tires).toEqual({ front_width_mm: 57, rear_width_mm: 2.4 })
    },
  )

  it('TestBikeSetupCaptureComponentsFlagSent', async () => {
    // Open "Setup anlegen", fill in a name, check "Montierte Teile festhalten", submit.
    const user = userEvent.setup()
    const newSetup: BikeSetup = { ...MOCK_SETUP_1, id: 's10', name: 'Neues Setup', is_active: false }
    vi.mocked(listBikeSetups).mockResolvedValueOnce([MOCK_SETUP_1]).mockResolvedValueOnce([MOCK_SETUP_1, newSetup])
    vi.mocked(createBikeSetup).mockResolvedValue(newSetup)

    renderPage('/gear/g1?tab=setups')

    // Wait for initial render.
    await screen.findByRole('combobox', { name: /Setup auswählen/i })

    // Click "Setup anlegen".
    const neuBtn = screen.getByRole('button', { name: 'Setup anlegen' })
    await user.click(neuBtn)

    // Fill in the name field.
    const nameInput = await screen.findByPlaceholderText('z. B. Park-Setup')
    await user.type(nameInput, 'Neues Setup')

    // Check "Montierte Teile festhalten".
    const captureCheckbox = screen.getByRole('checkbox', { name: /Montierte Teile festhalten/i })
    await user.click(captureCheckbox)
    expect(captureCheckbox).toBeChecked()

    // Submit the form.
    const saveButtons = screen.getAllByRole('button', { name: 'Speichern' })
    await user.click(saveButtons[0])

    // createBikeSetup must have been called with capture_components: true.
    await waitFor(() => {
      expect(createBikeSetup).toHaveBeenCalledWith('g1', expect.objectContaining({ capture_components: true }))
    })
  })

  it('TestBikeSetupFormUsesBikeUnitsAndFlipchipPosition', async () => {
    const user = userEvent.setup()
    const newSetup: BikeSetup = { ...MOCK_SETUP_1, id: 's11', name: 'Unit Setup', is_active: false }
    vi.mocked(listBikeSetups).mockResolvedValue([MOCK_SETUP_1])
    vi.mocked(createBikeSetup).mockResolvedValue(newSetup)

    renderPage('/gear/g1?tab=setups')

    await screen.findByRole('combobox', { name: /Setup auswählen/i })
    await user.click(screen.getByRole('button', { name: 'Setup anlegen' }))

    await user.type(await screen.findByPlaceholderText('z. B. Park-Setup'), 'Unit Setup')
    await user.click(screen.getByRole('button', { name: 'Hintere Federung' }))
    await user.click(screen.getByRole('button', { name: 'Reifen' }))
    expect(screen.getByLabelText('Flipchip-Position')).toBeInTheDocument()
    expect(screen.getByLabelText('Vorne: Breite (in)')).toBeInTheDocument()
    expect(screen.getByLabelText('Vorne: Druck (bar)')).toBeInTheDocument()
    expect(screen.queryByLabelText('Vorne: Breite (mm)')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Vorne: Druck (PSI)')).not.toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Flipchip-Position'), 'low')
    await user.type(screen.getByLabelText('Vorne: Breite (in)'), '2.5')
    await user.type(screen.getByLabelText('Vorne: Druck (bar)'), '1.7')

    const saveButtons = screen.getAllByRole('button', { name: 'Speichern' })
    await user.click(saveButtons[0])

    await waitFor(() => {
      expect(createBikeSetup).toHaveBeenCalledWith(
        'g1',
        expect.objectContaining({
          suspension_rear: expect.objectContaining({ flipchip_position: 'low' }),
          tires: expect.objectContaining({
            front_width_in: 2.5,
            front_pressure_bar: 1.7,
          }),
        }),
      )
    })
  })

  it('TestBikeSetupCaptureComponentsHelpUsesIconWithoutBrokenGlyph', async () => {
    const user = userEvent.setup()
    vi.mocked(listBikeSetups).mockResolvedValue([MOCK_SETUP_1])

    renderPage('/gear/g1?tab=setups')

    await screen.findByRole('combobox', { name: /Setup auswählen/i })
    await user.click(screen.getByRole('button', { name: 'Setup anlegen' }))

    expect(screen.getByLabelText(/Speichert im Setup eine Liste der Teile/i)).toBeInTheDocument()
    expect(screen.queryByText('ⓘ')).not.toBeInTheDocument()
  })

  it('TestBikeSetupActivationDoesNotPromptComponentChange', async () => {
    // Render setup with snapshot, click "Aktivieren"; verify activateBikeSetup is called
    // and no component-mutation prompt appears.
    const user = userEvent.setup()
    const activatedSetup: BikeSetup = { ...MOCK_SETUP_WITH_SNAPSHOT, is_active: true }
    vi.mocked(listBikeSetups).mockResolvedValueOnce([MOCK_SETUP_WITH_SNAPSHOT]).mockResolvedValueOnce([activatedSetup])
    vi.mocked(activateBikeSetup).mockResolvedValue(activatedSetup)

    renderPage('/gear/g1?tab=setups')

    // Wait for setup to render.
    await screen.findByRole('combobox', { name: /Setup auswählen/i })

    // Click "Aktivieren".
    const aktivierenBtn = await screen.findByRole('button', { name: 'Aktivieren' })
    await user.click(aktivierenBtn)

    // activateBikeSetup must have been called with 's3' as the first argument.
    await waitFor(() => {
      expect(activateBikeSetup).toHaveBeenCalled()
      expect(vi.mocked(activateBikeSetup).mock.calls[0][0]).toBe('s3')
    })

    // No component-mutation prompt / dialog should have appeared.
    expect(screen.queryByText(/Teile.*geändert/i)).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

const overdueInspection = {
  counts: noticeCounts({ open: 4, tasks: 3, measurements: 1, parts: 1, all: 6, due: 3, dueSoon: 1, unclear: 2 }),
  matches: 4,
  rows: null,
  first: {
    id: 'notice-inspect',
    kind: 'task',
    name: 'Vorderreifen prüfen',
    target: { kind: 'part', id: 'tyre' },
    targetName: 'Vorderreifen #42',
    state: 'overdue',
  },
}

describe('GearDetailPage before and after the workshop takeover', () => {
  beforeEach(() => {
    // The original parts list scrolls a linked part into view; jsdom has no layout.
    Element.prototype.scrollIntoView = vi.fn()
  })

  it('keeps the original header, tabs and editors for accounts not yet in the workshop', async () => {
    renderPage('/gear/g1')
    const tabs = await screen.findAllByRole('tab')
    expect(tabs.map(tab => tab.textContent)).toEqual(['Stammdaten', 'Sportarten', 'Teile', 'Setups', 'Verschleiß'])
    expect(screen.getByRole('button', { name: 'Status ändern' })).toBeInTheDocument()
    expect(screen.queryByText('workshop parts body')).not.toBeInTheDocument()
    expect(screen.queryByText('Heute')).not.toBeInTheDocument()
  })

  it('explains on the original page that the switch to the workshop history waits for a retry', async () => {
    mockWorkshop.takeover['owner-a'] = { state: 'retrying', nextAttemptAt: '2030-01-02T10:00:00Z' }
    renderPage('/gear/g1')
    const notice = await screen.findByText('Die Umstellung auf die Werkstatthistorie wartet')
    expect(notice.closest('[role="status"]')).toHaveTextContent('Du musst nichts tun.')
    expect(screen.getByRole('button', { name: 'Status ändern' })).toBeInTheDocument()
  })

  it('shows the workshop header and tabs for accounts kept in the workshop', async () => {
    const user = userEvent.setup()
    mockWorkshop.activated['owner-a'] = true
    renderPage('/gear/g1')
    expect(await screen.findByText('workshop parts body')).toBeInTheDocument()
    const tabs = screen.getAllByRole('tab')
    expect(tabs.map(tab => tab.textContent)).toEqual([
      'Teile',
      'Wartung & Verschleiß',
      'Historie',
      'Kosten',
      'Setups',
      'Stammdaten',
    ])
    // Phones wrap the tabs into rows of 40 px targets instead of a strip that scrolls out of sight.
    const tabList = screen.getByRole('tablist', { name: 'Bereiche der Ausrüstung' })
    expect(tabList).toHaveClass('flex-wrap', 'w-full', 'sm:flex-nowrap')
    expect(tabList).not.toHaveClass('w-max')
    for (const tab of tabs) expect(tab).toHaveClass('max-sm:min-h-10', 'max-sm:flex-auto')
    expect(screen.getByRole('tab', { name: 'Teile' })).toHaveAttribute('data-state', 'active')
    expect(screen.queryByRole('button', { name: 'Status ändern' })).not.toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Status ändern' })).toBeInTheDocument()
    for (const [name, body, search] of [
      ['Wartung & Verschleiß', 'workshop care body', '?tab=wear'],
      ['Historie', 'workshop history body', '?tab=history'],
      ['Kosten', 'workshop costs body', '?tab=costs'],
    ] as const) {
      await user.click(screen.getByRole('tab', { name }))
      expect(await screen.findByText(body)).toBeInTheDocument()
      expect(screen.getByTestId('location')).toHaveTextContent(search)
    }
    await user.click(screen.getByRole('tab', { name: 'Setups' }))
    expect(await screen.findByRole('heading', { name: 'Setups' })).toBeInTheDocument()
    await user.click(screen.getByRole('tab', { name: 'Stammdaten' }))
    expect(await screen.findByText('workshop overview body')).toBeInTheDocument()
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=data')
  })

  it('marks the maintenance tab while the header alone counts what is due', async () => {
    mockWorkshop.activated['owner-a'] = true
    mockWorkshop.notices['owner-a'] = overdueInspection
    renderPage('/gear/g1')
    const tab = await screen.findByRole('tab', { name: 'Wartung & Verschleiß, 3 jetzt fällig' })
    expect(tab).toHaveTextContent(/^Wartung & Verschleiß$/)
    expect(screen.getAllByText(/3 jetzt fällig/)).toHaveLength(1)
    expect(screen.getByRole('tab', { name: 'Historie' })).toBeInTheDocument()
  })

  it('shows the scope in the breadcrumb and adds equipment from the picker', async () => {
    const user = userEvent.setup()
    mockWorkshop.activated['owner-a'] = true
    renderPage('/gear/g1?period=thisYear')
    const crumb = await screen.findByRole('link', { name: 'Räder' })
    expect(crumb).toHaveAttribute('href', '/gear?period=thisYear&type=bike')
    const picker = screen.getByRole('combobox', { name: 'Ausrüstung wechseln' })
    await user.selectOptions(picker, '＋ Ausrüstung hinzufügen')
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(picker).toHaveValue('g1')
  })

  it('falls back from setups to components for equipment other than bikes', async () => {
    mockWorkshop.activated['owner-a'] = true
    vi.mocked(fetchGearDetail).mockResolvedValue({
      ...MOCK_GEAR,
      type: 'shoes.running',
      scope: 'shoes',
      components: [],
    })
    renderPage('/gear/g1?tab=setups')
    expect(await screen.findByText('workshop parts body')).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: 'Setups' })).not.toBeInTheDocument()
  })

  it.each([
    ['', ''],
    ['?tab=stammdaten', '?tab=data'],
    ['?tab=overview', '?tab=data'],
    ['?tab=overview&section=sports', '?tab=data&section=sports'],
    ['?section=geometry', '?section=geometry&tab=data'],
    ['?tab=geometry', '?tab=data&section=geometry'],
    ['?tab=sports&period=thisYear', '?tab=data&period=thisYear&section=sports'],
    ['?tab=data', '?tab=data'],
    ['?tab=components&component=c1', '?tab=components&component=c1'],
    ['?part=c1', '?component=c1&tab=components'],
    ['?tab=components&part=c1', '?tab=components&component=c1'],
    ['?tab=setups', '?tab=setups'],
    ['?tab=wear', '?tab=wear'],
  ])('rewrites the older workshop link %s to %s', async (from, to) => {
    mockWorkshop.activated['owner-a'] = true
    renderPage(`/gear/g1${from}`)
    await screen.findAllByRole('tab')
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(to))
  })

  it.each([
    ['?tab=overview', '', 'Stammdaten'],
    ['?tab=overview&section=sports', '?tab=sports', 'Sportarten'],
    ['?section=geometry', '?tab=geometry', 'Stammdaten'],
    ['?tab=data', '', 'Stammdaten'],
    ['?tab=history', '', 'Stammdaten'],
    ['?tab=costs&period=thisYear', '?period=thisYear', 'Stammdaten'],
    ['?part=c1', '?component=c1&tab=components', 'Teile'],
    ['?tab=sports', '?tab=sports', 'Sportarten'],
    ['?tab=wear', '?tab=wear', 'Verschleiß'],
  ])('opens %s on the original tabs before the takeover as %s', async (from, to, active) => {
    renderPage(`/gear/g1${from}`)
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(to))
    expect(await screen.findByRole('tab', { name: active })).toHaveAttribute('data-state', 'active')
  })

  it("shows today's most urgent notice in every tab and keeps the range when opening it", async () => {
    const user = userEvent.setup()
    mockWorkshop.activated['owner-a'] = true
    mockWorkshop.notices['owner-a'] = overdueInspection
    renderPage('/gear/g1?tab=costs&period=lastYear')
    expect(await screen.findByText('workshop costs body')).toBeInTheDocument()
    const today = await screen.findByRole('button', { name: /Vorderreifen #42 · Vorderreifen prüfen/ })
    expect(screen.getByRole('button', { name: '3 jetzt fällig · 1 bald fällig · 2 zu klären' })).toBeInTheDocument()
    await user.click(today)
    // Case 23: the header opens the overdue inspection and keeps the earlier range for the way back.
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe(
        '?period=lastYear&tab=wear&care=tasks&focus=notice-inspect&careFilter=all',
      ),
    )
    expect(await screen.findByText('workshop care body')).toBeInTheDocument()
  })

  it('does not show workshop data of the previous account after switching accounts', async () => {
    mockWorkshop.activated['owner-a'] = true
    mockWorkshop.notices['owner-a'] = overdueInspection
    const { rerenderPage } = renderPage('/gear/g1')
    expect(await screen.findByRole('button', { name: /Vorderreifen prüfen/ })).toBeInTheDocument()

    mockWorkshop.user = 'owner-b'
    rerenderPage()
    expect(await screen.findByRole('tab', { name: 'Stammdaten' })).toBeInTheDocument()
    expect(screen.queryByText(/Vorderreifen prüfen/)).not.toBeInTheDocument()
    expect(screen.queryByText('workshop parts body')).not.toBeInTheDocument()
    expect(mockWorkshop.requests.some(request => request.user === 'owner-b')).toBe(true)
  })
})

describe('GearDetailPage for merged or converted equipment', () => {
  it('opens the kept equipment for an address of merged equipment', async () => {
    mockWorkshop.activated['owner-a'] = true
    mockWorkshop.redirects['g-old'] = { kind: 'gear', id: 'g1' }
    vi.mocked(fetchGearDetail).mockImplementation(id =>
      id === 'g1' ? Promise.resolve(MOCK_GEAR) : Promise.reject(new ApiError(404, 'not found')),
    )
    renderPage('/gear/g-old?tab=history&period=thisYear')
    expect(await screen.findByText('workshop history body')).toBeInTheDocument()
    expect(screen.getByTestId('pathname')).toHaveTextContent('/gear/g1')
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=history&period=thisYear')
    expect(screen.queryByText(/Ausrüstung nicht gefunden/)).not.toBeInTheDocument()
  })

  it('opens the part for an address of equipment converted into a part', async () => {
    mockWorkshop.activated['owner-a'] = true
    mockWorkshop.redirects['g-old'] = { kind: 'part', id: 'p-chain' }
    vi.mocked(fetchGearDetail).mockRejectedValue(new ApiError(404, 'not found'))
    renderPage('/gear/g-old?period=thisYear&tab=costs')
    expect(await screen.findByText('workshop overview page')).toBeInTheDocument()
    expect(screen.getByTestId('pathname')).toHaveTextContent(/^\/gear$/)
    expect(screen.getByTestId('location')).toHaveTextContent('?period=thisYear&tab=components&component=p-chain')
  })

  it('still reports equipment that does not exist', async () => {
    mockWorkshop.activated['owner-a'] = true
    vi.mocked(fetchGearDetail).mockRejectedValue(new ApiError(404, 'not found'))
    renderPage('/gear/missing')
    expect(await screen.findByText(/Ausrüstung nicht gefunden/)).toBeInTheDocument()
  })
})

describe('GearDetailPage when the workshop cannot be read', () => {
  it('keeps the address and loads the workshop again on request', async () => {
    const user = userEvent.setup()
    mockWorkshop.activated['owner-a'] = true
    // The first read and both retries fail.
    mockWorkshop.failures = [0, 1, 2].map(() => new ApiError(503, 'unavailable'))
    renderPage('/gear/g1?tab=history')
    const notice = await screen.findByRole('alert')
    expect(notice).toHaveTextContent('Die Werkstatt lässt sich gerade nicht laden.')
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=history')
    await user.click(within(notice).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('workshop history body')).toBeInTheDocument()
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=history')
  })

  it('keeps the original page without a notice for equipment the workshop does not list', async () => {
    mockWorkshop.failures = [new ApiError(404, 'not found')]
    renderPage('/gear/g1')
    expect(await screen.findByRole('button', { name: 'Status ändern' })).toBeInTheDocument()
    expect(screen.queryByText(/Die Werkstatt lässt sich gerade nicht laden/)).not.toBeInTheDocument()
  })
})

describe('GearDetailPage writes that now belong in the workshop', () => {
  it('takes the entries of the open form along when the server refuses to save them', async () => {
    const user = userEvent.setup()
    const problem = { status: 409, code: 'workshop_preview_required', target: { kind: 'part', id: 'c1' } }
    vi.mocked(updateGear).mockRejectedValueOnce(new ApiError(409, JSON.stringify(problem), problem))
    renderPage('/gear/g1')
    await user.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    const name = screen.getByLabelText(/^Name/)
    await user.clear(name)
    await user.type(name, 'Umbenanntes Rad')
    mockWorkshop.activated['owner-a'] = true
    await user.click(screen.getByRole('button', { name: 'Speichern' }))
    await user.click(await screen.findByRole('button', { name: 'In der Werkstatt öffnen' }))
    const editor = await screen.findByRole('dialog')
    expect(within(editor).getByLabelText(/^Name/)).toHaveValue('Umbenanntes Rad')
    expect(screen.getByTestId('pathname')).toHaveTextContent('/gear/g1')
  })

  it('offers to open the workshop when the server requires a preview', async () => {
    const user = userEvent.setup()
    const problem = { status: 409, code: 'workshop_preview_required', title: 'Workshop preview required' }
    vi.mocked(updateGearStatus).mockRejectedValueOnce(new ApiError(409, JSON.stringify(problem), problem))
    renderPage('/gear/g1')

    await user.click(await screen.findByRole('button', { name: 'Status ändern' }))
    // The account was taken over meanwhile, e.g. in another tab.
    mockWorkshop.activated['owner-a'] = true
    await user.click(screen.getByRole('button', { name: 'Einlagern' }))

    const notice = await screen.findByRole('alert')
    expect(notice).toHaveTextContent('Die Änderung wurde nicht gespeichert')
    await user.click(within(notice).getByRole('button', { name: 'In der Werkstatt öffnen' }))
    expect(await screen.findByText('workshop parts body')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('keeps other failed writes out of the workshop notice', async () => {
    const user = userEvent.setup()
    vi.mocked(updateGearStatus).mockRejectedValueOnce(new ApiError(409, '{}', { code: 'gear.name_ambiguous' }))
    renderPage('/gear/g1')
    await user.click(await screen.findByRole('button', { name: 'Status ändern' }))
    await user.click(screen.getByRole('button', { name: 'Einlagern' }))
    await waitFor(() => expect(updateGearStatus).toHaveBeenCalled())
    expect(screen.queryByText(/In der Werkstatt öffnen/)).not.toBeInTheDocument()
  })
})
