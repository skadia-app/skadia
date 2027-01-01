import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { cacheSegmentResults, expectSegmentResultsOutdated } from '@/test/segmentResults'
import SegmentDetailPage from './SegmentDetailPage'

const mocks = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  fetchSegmentPerformances: vi.fn(),
  fetchSegmentLeaderboard: vi.fn(),
  fetchSegmentVersions: vi.fn(),
  jobs: vi.fn(),
  publishSegment: vi.fn(),
  updateSegment: vi.fn(),
  getMe: vi.fn(),
  openModal: vi.fn(),
  addToast: vi.fn(),
}))
const mockFeatures = vi.hoisted(() => ({
  segment_publish: { configured: true, available: true },
  segment_recompute: { configured: false, available: false },
}))
const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

vi.mock('@/api/segments', async () => {
  const actual = await vi.importActual<typeof import('@/api/segments')>('@/api/segments')
  return {
    ...actual,
    fetchSegment: mocks.fetchSegment,
    fetchSegmentPerformances: mocks.fetchSegmentPerformances,
    fetchSegmentLeaderboard: mocks.fetchSegmentLeaderboard,
    fetchSegmentVersions: mocks.fetchSegmentVersions,
    publishSegment: mocks.publishSegment,
    updateSegment: mocks.updateSegment,
    recomputeSegment: vi.fn(),
    deleteSegment: vi.fn().mockResolvedValue(undefined),
    exportSegment: vi.fn(),
  }
})

vi.mock('@/api/auth', () => ({
  getMe: mocks.getMe,
}))

vi.mock('@/lib/modal', () => ({
  useModal: () => ({ openModal: mocks.openModal }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => ({ jobs: mocks.jobs() }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: { features: mockFeatures } }),
}))

const mapSources = vi.hoisted(() => new Map<string, { data: GeoJSON.Feature }>())
const mapLayers = vi.hoisted(() => new Set<string>())
const mapEvents = vi.hoisted(() => ({
  create: vi.fn(),
  fit: vi.fn(),
  setStyle: vi.fn(),
  contains: vi.fn(),
  extend: vi.fn(),
  center: 1,
  style: 'light',
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ style: { version: 8, sources: {}, layers: [] }, styleKey: mapEvents.style }),
}))
vi.mock('@/lib/maplibre', () => ({
  LngLatBounds: class {
    extend() {
      return this
    }
  },
  Map: class {
    styleLoaded?: () => void
    constructor() {
      mapEvents.create()
    }
    on(event: string, callback: () => void) {
      if (event === 'load') callback()
      if (event === 'style.load') this.styleLoaded = callback
    }
    setStyle() {
      mapEvents.setStyle()
      mapLayers.clear()
      mapSources.clear()
      this.styleLoaded?.()
    }
    getBounds() {
      return { contains: mapEvents.contains, extend: mapEvents.extend }
    }
    getCenter() {
      return { lng: mapEvents.center }
    }
    fitBounds = mapEvents.fit
    getSource(id: string) {
      return mapSources.get(id)
    }
    addSource(id: string, source: { data: GeoJSON.Feature }) {
      mapSources.set(id, source)
    }
    removeSource(id: string) {
      mapSources.delete(id)
    }
    getLayer(id: string) {
      return mapLayers.has(id)
    }
    addLayer(layer: { id: string }) {
      mapLayers.add(layer.id)
    }
    removeLayer(id: string) {
      mapLayers.delete(id)
    }
    remove() {
      mapSources.clear()
      mapLayers.clear()
    }
  },
}))
vi.mock('@/components/SegmentDetail/OwnTimesList', () => ({
  OwnTimesList: ({ times, hasRanking }: { times?: { id: string }[]; hasRanking: boolean }) => (
    <div data-testid="own-times" data-ranking={hasRanking}>
      {times?.map(p => p.id).join(' ')}
    </div>
  ),
}))
vi.mock('@/components/SegmentDetail/SegmentPerformanceChart', () => ({
  SegmentPerformanceChart: ({
    performances,
    dateFiltered,
  }: {
    performances: { id: string }[]
    dateFiltered: boolean
  }) => (
    <div data-testid="segment-performance-chart" data-date-filtered={dateFiltered}>
      {performances.map(p => p.id).join(' ')}
    </div>
  ),
}))
vi.mock('@/components/SegmentDetail/FavoriteButton', () => ({
  FavoriteButton: () => <button type="button">Favorit</button>,
}))
vi.mock('@/components/target-overlays/TargetOverlayTabs', () => ({
  default: () => <div data-testid="target-overlay-tabs" />,
}))
vi.mock('@/components/SegmentEditModal', () => ({
  default: ({ focusVisibility }: { focusVisibility?: boolean }) => (
    <div data-testid="segment-edit-modal" data-focus-visibility={focusVisibility} />
  ),
}))
vi.mock('@/components/DifficultyBadge', () => ({
  default: () => <span data-testid="difficulty-badge" />,
}))
vi.mock('@/components/DateRangePicker', () => ({
  default: ({ onChange }: { onChange: (from: string, to: string) => void }) => (
    <button type="button" data-testid="date-range-picker" onClick={() => onChange('2026-01-01', '2026-12-31')}>
      2026
    </button>
  ),
}))

function segmentFixture(overrides: Record<string, unknown> = {}) {
  return {
    id: 'seg-1',
    name: 'Testsegment',
    sport_group: 'bike',
    segment_type: 'standard',
    segment_type_meta: {},
    effort_count: 0,
    athlete_count: 0,
    ridden_count: 0,
    is_favorite: false,
    visibility: 'private' as const,
    created_by: 'user-1',
    created_at: '2026-05-22T00:00:00Z',
    bidirectional: true,
    ...overrides,
  }
}

function Address() {
  return <output data-testid="address">{useLocation().search}</output>
}

function renderPage(search = '') {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <MemoryRouter initialEntries={[`/segments/seg-1${search}`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route
            path="/segments/:id"
            element={
              <>
                <SegmentDetailPage />
                <Address />
              </>
            }
          />
          <Route path="/segments" element={<div>Segmentliste</div>} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return queryClient
}

describe('SegmentDetailPage publish privacy gate', () => {
  beforeEach(() => {
    mapEvents.create.mockClear()
    mapEvents.fit.mockClear()
    mapEvents.setStyle.mockClear()
    mapEvents.contains.mockReset().mockReturnValue(true)
    mapEvents.extend.mockClear()
    mapEvents.center = 1
    mapEvents.style = 'light'
    mocks.fetchSegment.mockReset()
    mocks.fetchSegmentPerformances.mockReset()
    mocks.fetchSegmentVersions.mockReset().mockResolvedValue({ versions: [], sports: [] })
    mocks.jobs.mockReset().mockReturnValue([])
    mocks.publishSegment.mockReset()
    mocks.getMe.mockReset()
    mocks.openModal.mockReset()
    mocks.addToast.mockReset()
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
    mockFeatures.segment_recompute = { configured: false, available: false }
    mocks.fetchSegment.mockResolvedValue(segmentFixture())
    mocks.fetchSegmentPerformances.mockResolvedValue({ performances: [], count: 0 })
    mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: false })
  })

  it('uses the same button size for course and detail edits', async () => {
    mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: false })
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ created_by: 'user-1', course_editable: true }))
    renderPage()
    const edit = await screen.findByRole('button', { name: 'Bearbeiten' })
    expect(screen.getByRole('button', { name: 'Strecke ändern' }).className).toBe(edit.className)
  })

  it.each([
    ['owner lift', 'user-1', true, true],
    ['old server', 'user-1', undefined, false],
    ['admin', 'other', true, false],
    ['anonymous', 'user-1', true, false],
    ['shared', 'other', undefined, false],
    ...['lap', 'checkpoint', 'map_lift', 'from_route', 'read_only'].map(
      (reason): [string, string, boolean, boolean] => [reason, 'user-1', false, false],
    ),
  ])('gates course editing by owner and server permission: %s', async (kind, owner, editable, visible) => {
    mocks.getMe.mockResolvedValue(kind === 'anonymous' ? null : { user_id: 'user-1', is_admin: kind === 'admin' })
    mocks.fetchSegment.mockResolvedValue(
      segmentFixture({
        created_by: owner,
        segment_type: kind === 'owner lift' ? 'lift' : 'standard',
        course_editable: editable,
        course_locked_reason: editable ? undefined : kind,
      }),
    )
    renderPage()
    await screen.findByText('Testsegment')
    expect(!!screen.queryByRole('button', { name: 'Strecke ändern' })).toBe(visible)
  })

  it('passes the selected version and its period to the segment map and restores focus on close', async () => {
    const old = JSON.stringify({
      type: 'LineString',
      coordinates: [
        [0, 1],
        [2, 1],
      ],
    })
    const current = JSON.stringify({
      type: 'LineString',
      coordinates: [
        [0, 1],
        [3, 1],
      ],
    })
    const boundary = '2025-03-01T00:00:00Z'
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ track_geojson: current }))
    let resolveAccount!: (value: { user_id: string; is_admin: boolean }) => void
    mocks.getMe.mockReturnValue(
      new Promise(resolve => {
        resolveAccount = resolve
      }),
    )
    const versions = [
      { id: 'a', position: 1, valid_from_at: null, valid_until_at: boundary, is_current: false, course_differs: true },
      { id: 'b', position: 2, valid_from_at: boundary, valid_until_at: null, is_current: true, course_differs: false },
    ]
    mocks.fetchSegmentVersions.mockResolvedValueOnce({ versions, sports: [] }).mockResolvedValue({
      versions: [
        { ...versions[0], track_geojson: old },
        { ...versions[1], track_geojson: current },
      ],
      sports: [],
    })
    renderPage()
    await waitFor(() => expect(mapSources.has('segment')).toBe(true))
    expect(mocks.fetchSegmentVersions).not.toHaveBeenCalled()
    resolveAccount({ user_id: 'user-1', is_admin: false })
    const toggle = await screen.findByRole('button', { name: 'Verlauf von Version 1 einblenden' })
    expect(mocks.fetchSegmentVersions).toHaveBeenCalledExactlyOnceWith('seg-1')
    fireEvent.click(toggle)
    const close = await screen.findByRole('button', { name: 'Früheren Verlauf ausblenden' })
    expect(mocks.fetchSegmentVersions).toHaveBeenLastCalledWith('seg-1', { includeGeometry: true })
    expect(mapEvents.fit).not.toHaveBeenCalled()
    expect(close).toHaveFocus()
    expect(close).toHaveAccessibleDescription(/Version 1.*2025/)
    expect(mapSources.get('segment')?.data.geometry).toEqual(JSON.parse(current))
    expect(mapSources.get('previous-segment')?.data.geometry).toEqual(JSON.parse(old))
    fireEvent.click(close)
    expect(toggle).toHaveFocus()
    expect(mapSources.has('previous-segment')).toBe(false)
    expect(mapLayers.has('previous-segment-line')).toBe(false)
    expect(mapSources.get('segment')?.data.geometry).toEqual(JSON.parse(current))
    expect(mapEvents.fit).not.toHaveBeenCalled()
    mapEvents.contains.mockReturnValue(false)
    fireEvent.click(toggle)
    expect(mapEvents.fit).toHaveBeenCalledTimes(1)
    mapEvents.style = 'dark'
    // Make the next render resolve a different base style while the line stays selected.
    fireEvent.click(screen.getByTestId('date-range-picker'))
    expect(mapSources.get('previous-segment')?.data.geometry).toEqual(JSON.parse(old))
    expect(mapEvents.setStyle).toHaveBeenCalledTimes(1)
    expect(mapLayers.has('previous-segment-outline')).toBe(true)
    expect(mapLayers.has('previous-segment-line')).toBe(true)
    expect(mapEvents.fit).toHaveBeenCalledTimes(1)
    expect(mapEvents.create).toHaveBeenCalledTimes(1)
  })

  describe('earlier course on the map', () => {
    const line = (...points: number[][]) => JSON.stringify({ type: 'LineString', coordinates: points })
    const boundary = '2025-03-01T00:00:00Z'
    const earlier = { id: 'a', position: 1, valid_from_at: null, valid_until_at: boundary, is_current: false }
    const today = { id: 'b', position: 2, valid_from_at: boundary, valid_until_at: null, is_current: true }
    const answer = (state: string, course?: string) => ({
      state,
      versions: [
        ...(course ? [{ ...earlier, course_differs: true, track_geojson: course }] : []),
        { ...today, course_differs: false },
      ],
      sports: [],
    })
    const shown = () => mapSources.get('previous-segment')?.data.geometry
    const show = async () =>
      fireEvent.click(await screen.findByRole('button', { name: 'Verlauf von Version 1 einblenden' }))

    beforeEach(() => mocks.fetchSegment.mockResolvedValue(segmentFixture({ track_geojson: line([0, 1], [3, 1]) })))

    it('keeps the line and the focus while the line is read again after an edit', async () => {
      const [before, after] = [line([0, 1], [2, 1]), line([0, 1], [1, 1])]
      mocks.fetchSegmentVersions.mockResolvedValue(answer('one', before))
      const client = renderPage()
      await show()
      await waitFor(() => expect(shown()).toEqual(JSON.parse(before)))
      const other = screen.getByRole('button', { name: 'Favorit' })
      other.focus()

      let resolve!: (value: unknown) => void
      mocks.fetchSegmentVersions.mockImplementation((_id: string, options?: { includeGeometry?: boolean }) =>
        options?.includeGeometry ? new Promise(done => (resolve = done)) : Promise.resolve(answer('two', after)),
      )
      invalidateSegmentResults(client)
      await waitFor(() =>
        expect(client.getQueryState(['segment-versions', 'seg-1', 'user-1', 'geometry', 'two'])).toBeDefined(),
      )
      expect(shown()).toEqual(JSON.parse(before))
      resolve(answer('two', after))
      await waitFor(() => expect(shown()).toEqual(JSON.parse(after)))
      expect(other).toHaveFocus()
    })

    it('reads the segment again when the version was removed elsewhere', async () => {
      const course = line([0, 1], [2, 1])
      mocks.fetchSegmentVersions.mockResolvedValueOnce(answer('one', course)).mockResolvedValue(answer('two'))
      renderPage()
      await show()
      await waitFor(() => expect(screen.queryByRole('button', { name: /Verlauf von Version 1/ })).toBeNull())
      expect(mocks.fetchSegment).toHaveBeenCalledTimes(2)
      expect(shown()).toBeUndefined()
    })

    it('looks for the line on the world copy of the camera', async () => {
      mapEvents.center = -179.995
      mapEvents.contains.mockImplementation(([lng]: [number, number]) => lng < -179)
      mocks.fetchSegmentVersions.mockResolvedValue(answer('one', line([179.75, 1], [-179.75, 1])))
      renderPage()
      await show()
      await waitFor(() => expect(shown()).toBeDefined())
      expect(mapEvents.contains.mock.calls).toEqual([[[-180.25, 1]], [[-179.75, 1]]])
      expect(mapEvents.fit).not.toHaveBeenCalled()
    })
  })

  it('confirms a privacy-zone publish conflict and retries with privacy_zone_confirmed', async () => {
    mocks.publishSegment
      .mockRejectedValueOnce(
        new ApiError(
          409,
          JSON.stringify({
            title: 'Privacy Confirmation Required',
            detail: 'the segment lies in one of your active privacy zones; confirm to show it to others',
          }),
          {
            title: 'Privacy Confirmation Required',
            detail: 'the segment lies in one of your active privacy zones; confirm to show it to others',
          },
        ),
      )
      .mockResolvedValueOnce({ status: 'queued', run_id: 'run-1' })

    renderPage()

    fireEvent.click(await screen.findByRole('button', { name: 'Veröffentlichen' }))
    const firstModal = await waitFor(() => mocks.openModal.mock.calls.at(-1)?.[0])
    firstModal.buttons.find((button: { label: string }) => button.label === 'Veröffentlichen')?.onClick()

    await waitFor(() => {
      expect(mocks.publishSegment).toHaveBeenCalledWith('seg-1')
    })
    const confirmationModal = await waitFor(() => {
      const latest = mocks.openModal.mock.calls.at(-1)?.[0]
      expect(latest.title).toBe('In einer privaten Zone')
      return latest
    })
    expect(confirmationModal.message).toContain('privaten Zonen')

    confirmationModal.buttons.find((button: { label: string }) => button.label === 'Trotzdem freigeben')?.onClick()

    await waitFor(() => {
      expect(mocks.publishSegment).toHaveBeenLastCalledWith('seg-1', { privacyZoneConfirmed: true })
    })
  })

  it('offers admins to publish lifts from map data only', async () => {
    mocks.getMe.mockResolvedValue({ user_id: 'admin-1', is_admin: true })
    renderPage()
    expect(await screen.findByRole('button', { name: 'Löschen' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Veröffentlichen' })).not.toBeInTheDocument()
    cleanup()

    mocks.fetchSegment.mockResolvedValue(segmentFixture({ segment_type: 'lift', osm_lift_id: 1 }))
    renderPage()
    expect(await screen.findByRole('button', { name: 'Veröffentlichen' })).toBeInTheDocument()
  })

  it('publishes a shared segment and shows why the server refuses', async () => {
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ visibility: 'shared', access_scope_id: 'scope-1' }))
    mocks.publishSegment.mockRejectedValueOnce(new ApiError(422, '', { detail: 'nicht erlaubt' }))
    renderPage()

    fireEvent.click(await screen.findByRole('button', { name: 'Veröffentlichen' }))
    const question = mocks.openModal.mock.calls.at(-1)?.[0]
    question.buttons.find((button: { label: string }) => button.label === 'Veröffentlichen')?.onClick()

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ title: 'Veröffentlichung fehlgeschlagen', message: 'nicht erlaubt' }),
      ),
    )
  })

  it('exposes supported edit and delete actions for checkpoint courses', async () => {
    mocks.fetchSegment.mockResolvedValue(
      segmentFixture({
        course_kind: 'checkpoint_sequence',
        control_summary: { control_count: 2, required_control_count: 2, primitive_kinds: ['point'] },
      }),
    )

    renderPage()

    expect(await screen.findByText('Checkpoint-Kurs')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Bearbeiten' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Löschen' })).toBeInTheDocument()
  })

  it('marks everything that shows segment times as outdated after deleting', async () => {
    const queryClient = renderPage()
    cacheSegmentResults(queryClient)

    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    await act(async () => {
      mocks.openModal.mock.calls[0]?.[0].buttons[1].onClick()
    })

    expect(await screen.findByText('Segmentliste')).toBeInTheDocument()
    expectSegmentResultsOutdated(queryClient)
  })

  it.each([
    { lift: 'a drawn', osm_lift_id: undefined, actions: 1 },
    { lift: 'an imported', osm_lift_id: -1, actions: 0 },
  ])('shows edit, recompute and delete $actions times for $lift lift', async ({ osm_lift_id, actions }) => {
    mockFeatures.segment_recompute = { configured: true, available: true }
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ segment_type: 'lift', osm_lift_id }))

    renderPage()

    // The publish button shows that the signed-in user is known and owns the segment.
    expect(await screen.findByRole('button', { name: 'Veröffentlichen' })).toBeInTheDocument()
    expect(screen.queryAllByRole('button', { name: 'Bearbeiten' })).toHaveLength(actions)
    expect(screen.queryAllByRole('button', { name: 'Löschen' })).toHaveLength(actions)
    expect(screen.queryAllByTitle('Matching neu berechnen')).toHaveLength(actions)
  })

  it.each([
    { lift: 'a drawn', osm_lift_id: undefined, message: 'Ein Recompute-Job wird gestartet.' },
    { lift: 'an imported', osm_lift_id: -1, message: 'Die Zeiten der erkannten Liftfahrten bleiben, wie sie sind.' },
  ])('asks before publishing $lift lift: $message', async ({ osm_lift_id, message }) => {
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ segment_type: 'lift', osm_lift_id }))
    mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: true })
    renderPage()

    fireEvent.click(await screen.findByRole('button', { name: 'Veröffentlichen' }))
    expect(mocks.openModal.mock.calls.at(-1)?.[0].message).toContain(message)
  })

  it.each([
    { answer: { status: 'publish queued', run_id: 'run-1' }, message: 'Recompute gestartet.' },
    { answer: { status: 'published' }, message: undefined },
  ])('after publishing with $answer.status says $message', async ({ answer, message }) => {
    mocks.publishSegment.mockResolvedValueOnce(answer)
    const queryClient = renderPage()
    cacheSegmentResults(queryClient)

    fireEvent.click(await screen.findByRole('button', { name: 'Veröffentlichen' }))
    const question = mocks.openModal.mock.calls.at(-1)?.[0]
    question.buttons.find((button: { label: string }) => button.label === 'Veröffentlichen')?.onClick()

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', message })),
    )
    // Now others can be on its list.
    expectSegmentResultsOutdated(queryClient)
  })

  it('uses generic labels for unknown segment taxonomy and climb values', async () => {
    mocks.fetchSegment.mockResolvedValue(
      segmentFixture({
        sport_group: 'mystery_group',
        segment_type: 'mystery_type',
        climb_type: 'mystery_climb',
      }),
    )

    renderPage()

    expect(await screen.findByText('Testsegment')).toBeInTheDocument()
    expect(screen.getByText('Unbekannte Sportgruppe')).toBeInTheDocument()
    expect(screen.getByText('Unbekannter Segmenttyp')).toBeInTheDocument()
    expect(screen.getByText('Unbekanntes Höhenprofil')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('mystery_group')
    expect(document.body).not.toHaveTextContent('mystery_type')
    expect(document.body).not.toHaveTextContent('mystery_climb')
  })

  it.each(['bergfahrt', 'talfahrt'])(
    'shows no unknown elevation profile for a lift with climb_type %s',
    async climbType => {
      mocks.fetchSegment.mockResolvedValue(
        segmentFixture({
          segment_type: 'lift',
          climb_type: climbType,
        }),
      )

      renderPage()

      expect(await screen.findByText('Testsegment')).toBeInTheDocument()
      expect(screen.getByText('Lift')).toBeInTheDocument()
      expect(screen.queryByText('Unbekanntes Höhenprofil')).not.toBeInTheDocument()
    },
  )

  it('formats segment distance and elevation with the selected user units', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    mocks.fetchSegment.mockResolvedValue(
      segmentFixture({
        distance_m: 1609.344,
        elevation_gain_m: 100,
      }),
    )

    renderPage()

    expect(await screen.findByText('Testsegment')).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.getByText('+328 ft')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('1.61 km')
    expect(document.body).not.toHaveTextContent('+100 m')
  })

  it('explains why a private zone hid the segment and lets the owner decide', async () => {
    mocks.fetchSegment.mockResolvedValue(
      segmentFixture({ state: 'seg-state-1', zone_hidden_at: '2026-12-01T08:00:00Z' }),
    )
    mocks.updateSegment.mockRejectedValueOnce(new ApiError(500, '', {})).mockResolvedValueOnce(segmentFixture())
    renderPage()

    expect(await screen.findByText(/weil es eine deiner privaten Zonen berührt hat/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Wieder freigeben' }))
    expect(screen.getByTestId('segment-edit-modal')).toHaveAttribute('data-focus-visibility', 'true')

    fireEvent.click(screen.getByRole('button', { name: 'Privat lassen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ title: 'Segment konnte nicht geändert werden' }),
      ),
    )
    mocks.fetchSegment.mockResolvedValue(segmentFixture())
    fireEvent.click(screen.getByRole('button', { name: 'Privat lassen' }))
    await waitFor(() => expect(screen.queryByText(/weil es eine deiner privaten Zonen/)).not.toBeInTheDocument())
    expect(mocks.updateSegment).toHaveBeenLastCalledWith('seg-1', { visibility: 'private', state: 'seg-state-1' })
  })

  it.each(['segment_recompute', 'segment_recalculation'])(
    'shows only an own running %s for this segment',
    async job_type => {
      const own = { user_id: 'user-1', entity_id: 'seg-1', status: 'running', job_type }
      mocks.jobs.mockReturnValue([
        { ...own, user_id: 'other' },
        { ...own, user_id: 'system' },
        { ...own, status: 'completed' },
        { ...own, entity_id: 'other' },
        { ...own, job_type: 'segment_publish' },
      ])
      mocks.getMe.mockResolvedValue({ user_id: 'user-1', is_admin: true })
      renderPage()
      await screen.findByRole('button', { name: 'Löschen' })
      expect(screen.queryByText('Zeiten werden gerade neu ausgewertet')).toBeNull()
      cleanup()
      mocks.jobs.mockReturnValue([own])
      renderPage()
      await waitFor(() => {
        const notices = screen.getAllByText('Zeiten werden gerade neu ausgewertet')
        expect(notices.length).toBeGreaterThanOrEqual(1)
        for (const notice of notices) expect(notice).toHaveAttribute('role', 'status')
      })
    },
  )

  it('offers an export only while there is a line', async () => {
    mocks.fetchSegment.mockResolvedValue(segmentFixture({ track_geojson: undefined }))
    renderPage()
    expect(await screen.findByRole('button', { name: /Karte|map/i })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /GPX|GeoJSON/ })).toBeNull()
  })

  it('tells the trend whether a date range is selected', async () => {
    mocks.fetchSegmentPerformances.mockResolvedValue({
      performances: [
        {
          id: 'ride',
          activity_id: 'a',
          started_at: '2026-05-10T10:00:00Z',
          sport_type: 'cycling',
          leaderboard_sport_type: 'cycling',
          comparable: false,
        },
      ],
      count: 1,
    })
    renderPage()
    expect(await screen.findByTestId('segment-performance-chart')).toHaveAttribute('data-date-filtered', 'false')
    fireEvent.click(screen.getByTestId('date-range-picker'))
    expect(screen.getByTestId('segment-performance-chart')).toHaveAttribute('data-date-filtered', 'true')
    expect(screen.getByTestId('own-times')).toHaveTextContent('ride')
  })

  it('applies one selection to the ride list and the trend', async () => {
    const ride = { started_at: '2026-05-10T10:00:00Z', sport_type: 'cycling', leaderboard_sport_type: 'cycling' }
    mocks.fetchSegmentPerformances.mockResolvedValue({
      performances: [
        { ...ride, id: 'there', activity_id: 'a', is_reverse: false },
        { ...ride, id: 'back', activity_id: 'b', is_reverse: true },
      ],
      count: 2,
    })
    renderPage()
    fireEvent.click(await screen.findByRole('radio', { name: 'Gegenrichtung (1)' }))
    expect(screen.getByTestId('own-times')).toHaveTextContent(/^back$/)
    expect(screen.getByTestId('segment-performance-chart')).toHaveTextContent(/^back$/)
  })

  describe('lists of times', () => {
    const ride = {
      id: 'ride',
      activity_id: 'a',
      started_at: '2026-05-10T10:00:00Z',
      sport_type: 'cycling',
      leaderboard_sport_type: 'cycling',
      is_reverse: false,
      elapsed_time_s: 50,
      ranked: true,
      own_rank: 1,
      own_best_time_s: 50,
    }
    const own = (...performances: object[]) =>
      mocks.fetchSegmentPerformances.mockResolvedValue({ performances, count: performances.length })
    const open = { visibility: 'public' }
    const offer = (forward: boolean) => ({
      reference_version_id: 'v',
      versions: [
        {
          id: 'v',
          position: 1,
          leaderboard_group_id: 'g',
          valid_from_at: null,
          valid_until_at: null,
          is_current: true,
        },
      ],
      sports: [
        {
          sport_type: 'cycling',
          groups: [{ leaderboard_group_id: 'g', public: { forward, reverse: false }, own: { forward: 1, reverse: 2 } }],
        },
      ],
    })

    beforeEach(() => {
      mocks.fetchSegmentLeaderboard.mockReset().mockResolvedValue([])
      mocks.fetchSegment.mockResolvedValue(segmentFixture(open))
    })

    it('opens own times first and loads the leaderboard only in its tab, with the versions of the page', async () => {
      own(ride)
      mocks.fetchSegmentVersions.mockResolvedValue(offer(true))
      renderPage('?note=1')
      const mine = await screen.findByRole('tab', { name: 'Meine Zeiten' })
      await waitFor(() => expect(screen.getByTestId('own-times')).toHaveTextContent('ride'))
      expect(mine).toHaveAttribute('aria-selected', 'true')
      expect(mocks.fetchSegmentLeaderboard).not.toHaveBeenCalled()
      expect(screen.getByTestId('address')).toHaveTextContent(/^\?note=1$/)

      fireEvent.mouseDown(screen.getByRole('tab', { name: 'Bestenliste' }))
      await waitFor(() => expect(mocks.fetchSegmentLeaderboard).toHaveBeenCalledTimes(1))
      expect(screen.getByRole('tab', { name: 'Bestenliste' })).toHaveAttribute('aria-selected', 'true')
      expect(screen.getByTestId('address')).toHaveTextContent('?note=1&tab=leaderboard')
      expect(screen.getByTestId('segment-performance-chart')).toBeInTheDocument()
      expect(mocks.fetchSegmentVersions).toHaveBeenCalledTimes(1)
    })

    it('opens the leaderboard for someone who never rode here, own times on request', async () => {
      renderPage()
      await waitFor(() =>
        expect(screen.getByRole('tab', { name: 'Bestenliste' })).toHaveAttribute('aria-selected', 'true'),
      )
      expect(await screen.findByText('Noch keine Einträge')).toBeInTheDocument()
      expect(screen.queryByTestId('segment-performance-chart')).toBeNull()
      fireEvent.mouseDown(screen.getByRole('tab', { name: 'Meine Zeiten' }))
      expect(await screen.findByTestId('own-times')).toBeInTheDocument()
      expect(screen.getByTestId('address')).toHaveTextContent('?tab=mine')
    })

    it('opens the tab from the address', async () => {
      own(ride)
      renderPage('?tab=leaderboard')
      expect(await screen.findByRole('tab', { name: 'Bestenliste' })).toHaveAttribute('aria-selected', 'true')
    })

    it.each([
      ['a private segment', { visibility: 'private' }, 'true'],
      ['a lift from map data', { ...open, segment_type: 'lift', osm_lift_id: 7 }, 'false'],
    ])('has only own times on %s, whatever the address says', async (_, overrides, ranking) => {
      own(ride)
      mocks.fetchSegment.mockResolvedValue(segmentFixture(overrides))
      renderPage('?tab=leaderboard')
      expect(await screen.findByRole('heading', { name: 'Meine Zeiten' })).toBeInTheDocument()
      expect(screen.getByTestId('own-times')).toHaveAttribute('data-ranking', ranking)
      expect(screen.queryByRole('tab')).toBeNull()
      expect(mocks.fetchSegmentLeaderboard).not.toHaveBeenCalled()
    })

    it('has only the leaderboard for a visitor without an account', async () => {
      mocks.getMe.mockResolvedValue(null)
      renderPage('?tab=mine')
      expect(await screen.findByRole('heading', { name: 'Bestenliste' })).toBeInTheDocument()
      expect(mocks.fetchSegmentPerformances).not.toHaveBeenCalled()
    })

    it('leads from the leaderboard to the more frequent own direction of the sport', async () => {
      own({ ...ride, id: 'up' }, { ...ride, id: 'down1', is_reverse: true }, { ...ride, id: 'down2', is_reverse: true })
      mocks.fetchSegmentVersions.mockResolvedValue(offer(false))
      renderPage('?tab=leaderboard')
      fireEvent.click(await screen.findByRole('radio', { name: 'Streckenrichtung (1)' }))
      fireEvent.click(await screen.findByRole('button', { name: 'Meine Zeiten öffnen' }))
      expect(await screen.findByTestId('own-times')).toHaveTextContent('down1 down2')
      expect(screen.getByTestId('address')).toHaveTextContent('?tab=mine')
    })

    it('says that own times failed to load and tries again', async () => {
      mocks.fetchSegmentPerformances.mockRejectedValueOnce(new Error('offline'))
      renderPage()
      expect(await screen.findByRole('alert')).toHaveTextContent('Deine Zeiten konnten nicht geladen werden.')
      expect(screen.getByRole('tab', { name: 'Meine Zeiten' })).toHaveAttribute('aria-selected', 'true')
      own(ride)
      fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
      await waitFor(() => expect(screen.getByTestId('own-times')).toHaveTextContent('ride'))
      expect(screen.queryByRole('alert')).toBeNull()
    })

    it('keeps tab and list while a period without rides applies', async () => {
      mocks.fetchSegmentPerformances.mockImplementation(async (_id: string, query?: { from?: string }) =>
        query?.from ? { performances: [], count: 0 } : { performances: [ride], count: 1 },
      )
      renderPage()
      await waitFor(() => expect(screen.getByTestId('own-times')).toHaveTextContent('ride'))
      fireEvent.click(screen.getByTestId('date-range-picker'))
      expect(screen.getByText('Zeiten für den gewählten Zeitraum werden geladen…')).toBeInTheDocument()
      await waitFor(() => expect(screen.getByTestId('own-times')).toBeEmptyDOMElement())
      expect(screen.getByRole('tab', { name: 'Meine Zeiten' })).toHaveAttribute('aria-selected', 'true')
      expect(screen.getByTestId('segment-performance-chart')).toHaveAttribute('data-date-filtered', 'true')
    })
  })
})
