import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import SegmentDetailPage from './SegmentDetailPage'

const mocks = vi.hoisted(() => ({
  fetchSegment: vi.fn(),
  fetchSegmentPerformances: vi.fn(),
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

vi.mock('@/components/SegmentDetail/SegmentMinimap', () => ({
  SegmentMinimap: () => <div data-testid="segment-minimap" />,
}))
vi.mock('@/components/SegmentDetail/SegmentActivityList', () => ({
  SegmentActivityList: ({ performances }: { performances: { id: string }[] }) => (
    <div data-testid="segment-activity-list">{performances.map(p => p.id).join(' ')}</div>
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

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <MemoryRouter initialEntries={['/segments/seg-1']}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route path="/segments/:id" element={<SegmentDetailPage />} />
          <Route path="/segments" element={<div>Segmentliste</div>} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return queryClient
}

describe('SegmentDetailPage publish privacy gate', () => {
  beforeEach(() => {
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

  it('opens the same leaderboard from the detail page', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Bestenliste' }))
    expect(await screen.findByRole('dialog', { name: 'Bestenliste' })).toBeInTheDocument()
    expect(await screen.findByText('Noch keine Einträge')).toBeInTheDocument()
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

  it('marks the cached segment lists as outdated after deleting', async () => {
    const queryClient = renderPage()
    queryClient.setQueryData(['segments', 'all-groups'], { segments: [], has_more: false })

    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    await act(async () => {
      mocks.openModal.mock.calls[0]?.[0].buttons[1].onClick()
    })

    expect(await screen.findByText('Segmentliste')).toBeInTheDocument()
    expect(queryClient.getQueryState(['segments', 'all-groups'])?.isInvalidated).toBe(true)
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
    expect(screen.queryAllByRole('button', { name: 'Bestenliste' })).toHaveLength(actions)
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
    renderPage()

    fireEvent.click(await screen.findByRole('button', { name: 'Veröffentlichen' }))
    const question = mocks.openModal.mock.calls.at(-1)?.[0]
    question.buttons.find((button: { label: string }) => button.label === 'Veröffentlichen')?.onClick()

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', message })),
    )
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
    expect(screen.getByTestId('segment-activity-list')).toHaveTextContent('ride')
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
    expect(screen.getByTestId('segment-activity-list')).toHaveTextContent(/^back$/)
    expect(screen.getByTestId('segment-performance-chart')).toHaveTextContent(/^back$/)
  })
})
