import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { Profiler, type ProfilerOnRenderCallback } from 'react'
import { Link, MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import type { SegmentEditorModalProps } from '@/components/SegmentEditorModal'
import SegmentsPage, { shouldFetchNextSegmentPage } from '../SegmentsPage'
import { cacheSegmentResults, expectSegmentResultsOutdated } from '@/test/segmentResults'

const mocks = vi.hoisted(() => ({
  fetchSegments: vi.fn(),
  recompute: vi.fn(),
  jobs: vi.fn(),
  openModal: vi.fn(),
  editorProps: null as SegmentEditorModalProps | null,
  hideUnused: false,
  capabilities: {
    features: {
      segment_recompute: { configured: true, available: true },
      segment_enrichment_suggest: { configured: true, available: true },
    },
  } as Record<string, unknown>,
}))
const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

vi.mock('@/api/segments', async () => {
  const actual = await vi.importActual<typeof import('@/api/segments')>('@/api/segments')
  return {
    ...actual,
    fetchSegments: mocks.fetchSegments,
    fetchSegmentVersions: vi.fn().mockResolvedValue({ versions: [], sports: [] }),
    fetchSegmentLeaderboard: vi.fn().mockResolvedValue([]),
    deleteSegment: vi.fn().mockResolvedValue(undefined),
    deleteSegments: vi.fn().mockResolvedValue({ deleted: 0 }),
    recomputeSegment: mocks.recompute,
    exportSegments: vi.fn(),
  }
})

vi.mock('@/components/SegmentEditorModal', async () => {
  const { default: Editor } = await vi.importActual<typeof import('@/components/SegmentEditorModal')>(
    '@/components/SegmentEditorModal',
  )
  return {
    default: (props: SegmentEditorModalProps) => {
      mocks.editorProps = props
      return <Editor {...props} />
    },
  }
})

vi.mock('@/api/auth', () => ({
  getMe: vi.fn().mockResolvedValue({ user_id: 'user-1', is_admin: false }),
}))

vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({
    hideUnused: mocks.hideUnused,
    getSportColor: (_sport: string, fallback: string) => fallback,
  }),
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => ({
    jobs: mocks.jobs(),
  }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ baseLayers: [], style: null, styleKey: null, isLoading: true }),
}))

vi.mock('@/lib/modal', () => ({
  useModal: () => ({ openModal: mocks.openModal }),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn() }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

function LocationProbe() {
  const location = useLocation()
  return (
    <>
      <div data-testid="location-search">{location.search}</div>
      <Link to="/segments?zone_hidden=true">hidden segments</Link>
    </>
  )
}

function renderSegmentsPage(initialEntry: string, onRender?: ProfilerOnRenderCallback) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const rendered = render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route
            path="/segments"
            element={
              <>
                {onRender ? (
                  <Profiler id="SegmentsPage" onRender={onRender}>
                    <SegmentsPage />
                  </Profiler>
                ) : (
                  <SegmentsPage />
                )}
                <LocationProbe />
              </>
            }
          />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return { ...rendered, queryClient }
}

describe('SegmentsPage filters', () => {
  beforeEach(() => {
    mocks.jobs.mockReset().mockReturnValue([])
    mocks.recompute.mockReset()
    mocks.fetchSegments.mockReset()
    mocks.fetchSegments.mockResolvedValue({ segments: [], has_more: false })
    mocks.capabilities = {
      features: {
        segment_recompute: { configured: true, available: true },
        segment_enrichment_suggest: { configured: true, available: true },
      },
    }
    mocks.hideUnused = false
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
  })

  it.each(['Segment zeichnen', 'Checkpoints'])('opens and closes %s without supplied track points', async title => {
    let commits = 0
    renderSegmentsPage('/segments', () => {
      // Fail quickly if opening the editor never settles instead of hanging in act().
      if (++commits > 20) throw new Error('The segment editor did not settle')
    })

    fireEvent.click(await screen.findByRole('button', { name: title }))
    expect(screen.getByRole('heading', { name: title })).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(screen.queryByRole('heading', { name: title })).not.toBeInTheDocument()
  })

  it('preserves explicit empty segment type selection after unchecking the last type', async () => {
    renderSegmentsPage('/segments?segment_types=wassersport')

    const wassersport = await screen.findByRole('checkbox', { name: 'Wassersport' })
    expect(wassersport).toBeChecked()

    fireEvent.click(wassersport)

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).toHaveTextContent('segment_types=')
    })

    for (const label of ['Standard', 'Trail', 'Rundkurs', 'Lift', 'Wintersport', 'Wassersport']) {
      expect(screen.getByRole('checkbox', { name: label })).not.toBeChecked()
    }
    expect(screen.getByText('Keine Segmente gefunden.')).toBeInTheDocument()
  })

  it('shows segments of every kind that a private zone hid', async () => {
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'seg-hidden',
          name: 'Example climb',
          sport_group: 'bike',
          segment_type: 'lap',
          segment_type_meta: {},
          effort_count: 0,
          athlete_count: 0,
          ridden_count: 0,
          is_favorite: false,
          visibility: 'private',
          zone_hidden_at: '2026-12-01T08:00:00Z',
          created_by: 'user-1',
          created_at: '2026-05-22T00:00:00Z',
          bidirectional: true,
        },
      ],
      has_more: false,
    })
    renderSegmentsPage('/segments?zone_hidden=true')

    expect(await screen.findByRole('img', { name: 'Wegen privater Zone verborgen' })).toBeInTheDocument()
    expect(mocks.fetchSegments).toHaveBeenLastCalledWith(
      expect.objectContaining({
        zone_hidden: true,
        segment_types: 'standard,trail,lap,lift,wintersport,wassersport',
        course_kinds: ['line', 'checkpoint_sequence'],
      }),
    )

    fireEvent.click(screen.getByRole('checkbox', { name: 'Checkpoint-Kurse', checked: true }))
    expect(await screen.findByRole('checkbox', { name: 'Checkpoint-Kurse', checked: false })).toBeInTheDocument()

    fireEvent.click(await screen.findByRole('checkbox', { name: 'Nur wegen privater Zone verborgene' }))
    await waitFor(() => expect(screen.getByTestId('location-search')).toBeEmptyDOMElement())
    expect(mocks.fetchSegments).toHaveBeenLastCalledWith(
      expect.objectContaining({ zone_hidden: undefined, segment_types: 'standard,trail,lap,wintersport,wassersport' }),
    )
  })

  it('starts with every kind when the filter for hidden segments is switched on', async () => {
    renderSegmentsPage('/segments?segment_types=trail&visibility=public')
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Nur wegen privater Zone verborgene' }))
    await waitFor(() => expect(screen.getByTestId('location-search')).toHaveTextContent(/^\?zone_hidden=true$/))
    expect(await screen.findByText('Kein Segment ist wegen einer privaten Zone verborgen.')).toBeInTheDocument()
  })

  it('follows a link to the hidden segments while the list is open', async () => {
    renderSegmentsPage('/segments?search=example')
    expect(await screen.findByDisplayValue('example')).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: 'Nur wegen privater Zone verborgene' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('link', { name: 'hidden segments' }))
    expect(
      await screen.findByRole('checkbox', { name: 'Nur wegen privater Zone verborgene', checked: true }),
    ).toBeInTheDocument()
    expect(screen.queryByDisplayValue('example')).not.toBeInTheDocument()
  })

  it('lists ridden and own segments until all segments are requested', async () => {
    renderSegmentsPage('/segments')

    const allToggle = await screen.findByRole('checkbox', { name: 'Alle anzeigen' })
    expect(allToggle).not.toBeChecked()

    await waitFor(() => {
      expect(mocks.fetchSegments).toHaveBeenCalledWith(
        expect.objectContaining({
          ridden_or_own: true,
        }),
      )
    })

    fireEvent.click(allToggle)

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).toHaveTextContent('show_all_segments=true')
    })
    await waitFor(() => {
      expect(screen.getByRole('checkbox', { name: 'Alle anzeigen' })).toBeChecked()
    })
    expect(mocks.fetchSegments).toHaveBeenCalledWith(
      expect.not.objectContaining({
        ridden_or_own: true,
      }),
    )
  })

  it('offers to show all segments when there are no ridden or own segments', async () => {
    renderSegmentsPage('/segments')

    expect(await screen.findByText('Keine gefahrenen oder eigenen Segmente gefunden.')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Alle anzeigen' }))

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).toHaveTextContent('show_all_segments=true')
    })
  })

  const listedSegment = {
    id: 'segment-new',
    name: 'Neues Segment',
    sport_group: 'generic',
    segment_type: 'standard',
    segment_type_meta: {},
    effort_count: 0,
    athlete_count: 0,
    ridden_count: 0,
    is_favorite: false,
    visibility: 'private' as const,
    created_by: 'user-1',
    created_at: '2026-05-07T00:00:00Z',
    bidirectional: false,
  }

  it('shows every segment the server lists, also without own efforts', async () => {
    mocks.fetchSegments.mockResolvedValue({ segments: [listedSegment], has_more: false })

    renderSegmentsPage('/segments')

    expect(await screen.findByText('Neues Segment')).toBeInTheDocument()
  })

  it.each([
    {
      name: 'a new lift adds its type to the default types',
      url: '/segments?search=Berg',
      created: { segment_type: 'lift' },
      want: { search: 'Berg', segment_types: 'standard,trail,lap,wintersport,wassersport,lift' },
    },
    {
      name: 'a new trail adds its type to the chosen types',
      url: '/segments?segment_types=lift&sport_group=bike',
      created: { segment_type: 'trail' },
      want: { sport_group: 'bike', segment_types: 'lift,trail' },
    },
    {
      name: 'a listed type changes nothing',
      url: '/segments?surface=Sand',
      created: { segment_type: 'standard' },
      want: { surface: 'Sand' },
    },
    {
      name: 'a new checkpoint course turns on checkpoint courses only',
      url: '/segments?segment_types=lift',
      created: { segment_type: 'standard', course_kind: 'checkpoint_sequence' as const },
      want: { segment_types: 'lift', checkpoint_courses: 'true' },
    },
  ])('after creating a segment, $name', async ({ url, created, want }) => {
    renderSegmentsPage(url)
    fireEvent.click(await screen.findByRole('button', { name: 'Segment zeichnen' }))
    const fetchesBefore = mocks.fetchSegments.mock.calls.length

    act(() => mocks.editorProps?.onSuccess({ ...listedSegment, ...created }))

    await waitFor(() => expect(mocks.fetchSegments.mock.calls.length).toBeGreaterThan(fetchesBefore))
    const search = new URLSearchParams(screen.getByTestId('location-search').textContent ?? '')
    expect(Object.fromEntries(search)).toEqual(want)
    expect(screen.queryByRole('heading', { name: 'Segment zeichnen' })).not.toBeInTheDocument()
  })

  it('looks up the used sport groups again after creating a segment', async () => {
    mocks.hideUnused = true
    const groupFetches = () => mocks.fetchSegments.mock.calls.filter(([params]) => params.limit === 500).length
    renderSegmentsPage('/segments')
    fireEvent.click(await screen.findByRole('button', { name: 'Segment zeichnen' }))
    await waitFor(() => expect(groupFetches()).toBe(1))

    act(() => mocks.editorProps?.onSuccess(listedSegment))

    await waitFor(() => expect(groupFetches()).toBe(2))
  })

  it('migrates legacy show_lifts URLs to the global all-segments toggle', async () => {
    renderSegmentsPage('/segments?segment_types=lift&show_lifts=true')

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).toHaveTextContent('segment_types=lift')
      expect(screen.getByTestId('location-search')).toHaveTextContent('show_all_segments=true')
      expect(screen.getByTestId('location-search')).not.toHaveTextContent('show_lifts')
    })
    expect(await screen.findByRole('checkbox', { name: 'Alle anzeigen' })).toBeChecked()
  })

  it('drops legacy show_lifts URLs without lift context without enabling all segments', async () => {
    renderSegmentsPage('/segments?show_lifts=true')

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).not.toHaveTextContent('show_lifts')
    })
    expect(screen.getByTestId('location-search')).not.toHaveTextContent('show_all_segments=true')
    expect(await screen.findByRole('checkbox', { name: 'Alle anzeigen' })).not.toBeChecked()
    expect(mocks.fetchSegments).toHaveBeenCalledWith(
      expect.objectContaining({
        ridden_or_own: true,
      }),
    )
  })

  it('keeps the recalculation in the core profile but hides the enrichment filters', async () => {
    mocks.capabilities = {
      features: {
        segment_recompute: { configured: true, available: true },
        segment_enrichment_suggest: { configured: false, available: false, reason: 'core_profile' },
      },
    }
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'seg-1',
          name: 'Core Segment',
          sport_group: 'foot',
          segment_type: 'standard',
          segment_type_meta: {},
          effort_count: 1,
          athlete_count: 1,
          ridden_count: 1,
          is_favorite: false,
          visibility: 'public',
          created_by: 'user-1',
          created_at: '2026-05-07T00:00:00Z',
          bidirectional: true,
        },
      ],
      has_more: false,
    })

    renderSegmentsPage('/segments')

    expect(await screen.findByText('Core Segment')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Segment zeichnen' })).toBeInTheDocument()
    expect(screen.getByTitle('Matching neu berechnen')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Erweiterte Filter/ }))

    expect(screen.queryByText('SAC-Skala')).not.toBeInTheDocument()
    expect(screen.queryByText('MTB-Skala')).not.toBeInTheDocument()
    expect(screen.queryByText('Belag')).not.toBeInTheDocument()
    expect(screen.getByText('Sichtbarkeit')).toBeInTheDocument()
  })

  it('uses generic labels for unknown segment taxonomy values', async () => {
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'unknown-taxonomy',
          name: 'Unbekanntes Segment',
          sport_group: 'mystery_group',
          segment_type: 'mystery_type',
          segment_type_meta: {},
          effort_count: 1,
          athlete_count: 1,
          ridden_count: 1,
          is_favorite: false,
          visibility: 'public',
          created_by: 'user-1',
          created_at: '2026-05-07T00:00:00Z',
          bidirectional: true,
        },
      ],
      has_more: false,
    })

    renderSegmentsPage('/segments')

    expect(await screen.findByText('Unbekanntes Segment')).toBeInTheDocument()
    const page = screen.getByText('Unbekanntes Segment').closest('main') ?? document.body
    expect(page).toHaveTextContent('Unbekannte Sportgruppe')
    expect(page).toHaveTextContent('Unbekannter Segmenttyp')
    expect(page).not.toHaveTextContent('mystery_group')
    expect(page).not.toHaveTextContent('mystery_type')
  })

  it('loads checkpoint courses through course kind filters', async () => {
    renderSegmentsPage('/segments?checkpoint_courses=true')

    const checkpointToggle = await screen.findByRole('checkbox', { name: 'Checkpoint-Kurse' })
    expect(checkpointToggle).toBeChecked()

    await waitFor(() => {
      expect(mocks.fetchSegments).toHaveBeenCalledWith(
        expect.objectContaining({
          course_kinds: ['line', 'checkpoint_sequence'],
        }),
      )
    })
  })

  it('labels checkpoint courses without showing the legacy standard type', async () => {
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'checkpoint-1',
          name: 'Freie Linie',
          sport_group: 'bike',
          segment_type: 'standard',
          segment_type_meta: {},
          effort_count: 1,
          athlete_count: 1,
          ridden_count: 1,
          is_favorite: false,
          visibility: 'public',
          created_by: 'user-1',
          created_at: '2026-05-07T00:00:00Z',
          bidirectional: false,
          course_kind: 'checkpoint_sequence',
          control_summary: { control_count: 3, required_control_count: 3, primitive_kinds: ['point'] },
        },
      ],
      has_more: false,
    })

    renderSegmentsPage('/segments?checkpoint_courses=true')

    expect(await screen.findByText('Freie Linie')).toBeInTheDocument()
    expect(screen.getByText('Checkpoint-Kurs')).toBeInTheDocument()
    expect(screen.getByText('3 Checkpoints')).toBeInTheDocument()
  })

  it('formats segment card distance and elevation with the selected user units', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'imperial-segment',
          name: 'Imperial Segment',
          sport_group: 'bike',
          segment_type: 'standard',
          segment_type_meta: {},
          effort_count: 1,
          athlete_count: 1,
          ridden_count: 1,
          is_favorite: false,
          visibility: 'public',
          created_by: 'user-1',
          created_at: '2026-05-07T00:00:00Z',
          bidirectional: true,
          distance_m: 1609.344,
          elevation_gain_m: 100,
        },
      ],
      has_more: false,
    })

    renderSegmentsPage('/segments')

    expect(await screen.findByText('Imperial Segment')).toBeInTheDocument()
    expect(screen.getByText('1.0 mi')).toBeInTheDocument()
    expect(screen.getByText('+328 ft')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('1.61 km')
    expect(document.body).not.toHaveTextContent('+100 m')
  })

  it('adds elevation-kind filters to URL state and segment requests', async () => {
    renderSegmentsPage('/segments?elevation_kind=uphill')

    expect(await screen.findByRole('checkbox', { name: 'Bergauf' })).toBeChecked()
    await waitFor(() => {
      expect(mocks.fetchSegments).toHaveBeenCalledWith(
        expect.objectContaining({
          elevation_kind: 'uphill',
        }),
      )
    })

    fireEvent.click(screen.getByRole('checkbox', { name: 'Bergauf' }))

    await waitFor(() => {
      expect(screen.getByTestId('location-search')).not.toHaveTextContent('elevation_kind')
    })
  })

  it('refreshes jobs after each confirmed start and tracks concurrent requests and own jobs separately', async () => {
    const card = { sport_group: 'bike', segment_type: 'trail', segment_type_meta: {}, created_by: 'user-1' }
    mocks.fetchSegments.mockResolvedValue({
      segments: ['a', 'b', 'c'].map(id => ({ ...card, id, name: id })),
      has_more: false,
    })
    const job = { entity_id: 'c', user_id: 'user-1', status: 'running', job_type: 'segment_recalculation' }
    mocks.jobs.mockReturnValue([job, { ...job, entity_id: 'a', user_id: 'another' }])
    let first!: (run: object) => void
    let second!: (run: object) => void
    mocks.recompute
      .mockReturnValueOnce(
        new Promise<object>(resolve => {
          first = resolve
        }),
      )
      .mockReturnValueOnce(
        new Promise<object>(resolve => {
          second = resolve
        }),
      )
    const { queryClient } = renderSegmentsPage('/segments')
    const refresh = vi.spyOn(queryClient, 'invalidateQueries')
    const [a, b, c] = await screen.findAllByTitle('Matching neu berechnen')
    await waitFor(() => expect(c).toBeDisabled())
    expect(a).toBeEnabled()
    fireEvent.click(a)
    fireEvent.click(b)
    await waitFor(() => expect(mocks.recompute).toHaveBeenCalledTimes(2))
    expect(refresh).not.toHaveBeenCalled()
    second({})
    await waitFor(() => expect(b).toBeEnabled())
    expect(a).toBeDisabled()
    expect(refresh).toHaveBeenCalledWith({ queryKey: ['active-jobs'] })
    first({})
    await waitFor(() => expect(a).toBeEnabled())
    expect(refresh).toHaveBeenCalledTimes(2)
    expect(c).toBeDisabled()
  })

  it('opens the leaderboard and returns focus to the trigger on Escape', async () => {
    mocks.fetchSegments.mockResolvedValue({
      segments: [{ id: 'course', name: 'Course', sport_group: 'bike', segment_type: 'trail', segment_type_meta: {} }],
      has_more: false,
    })
    const { queryClient } = renderSegmentsPage('/segments')
    const trigger = await screen.findByTitle('Bestenliste')
    trigger.focus()
    fireEvent.click(trigger)
    const dialog = screen.getByRole('dialog', { name: 'Bestenliste' })
    expect(dialog).toContainElement(document.activeElement as HTMLElement)
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(dialog).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()

    fireEvent.click(trigger)
    mocks.fetchSegments.mockResolvedValue({ segments: [], has_more: false })
    await act(() => queryClient.invalidateQueries({ queryKey: ['segments'] }))
    await waitFor(() => expect(screen.queryByTitle('Bestenliste')).not.toBeInTheDocument())
    expect(within(screen.getByRole('dialog', { name: 'Bestenliste' })).getByText('Course')).toBeInTheDocument()
  })

  it('exposes checkpoint course edit and delete actions in the list', async () => {
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        {
          id: 'checkpoint-actions',
          name: 'Checkpoint-Aktionen',
          sport_group: 'bike',
          segment_type: 'standard',
          segment_type_meta: {},
          effort_count: 1,
          athlete_count: 1,
          ridden_count: 1,
          is_favorite: false,
          visibility: 'public',
          created_by: 'user-1',
          created_at: '2026-05-22T00:00:00Z',
          bidirectional: false,
          course_kind: 'checkpoint_sequence',
          control_summary: { control_count: 2, required_control_count: 2, primitive_kinds: ['point'] },
        },
      ],
      has_more: false,
    })

    const { queryClient } = renderSegmentsPage('/segments?checkpoint_courses=true')

    expect(await screen.findByText('Checkpoint-Aktionen')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Bearbeiten' })).toBeInTheDocument()

    // Everything that shows its times loads again, whether one or several are deleted.
    cacheSegmentResults(queryClient)
    fireEvent.click(screen.getByRole('button', { name: 'Löschen' }))
    await act(async () => mocks.openModal.mock.calls.at(-1)?.[0].buttons[1].onClick())
    await waitFor(() => expectSegmentResultsOutdated(queryClient))

    cacheSegmentResults(queryClient)
    fireEvent.click(screen.getByRole('button', { name: 'Auswählen' }))
    fireEvent.click(screen.getByText('Checkpoint-Aktionen'))
    fireEvent.click(screen.getByText('Löschen'))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Endgültig löschen' }))
    await waitFor(() => expectSegmentResultsOutdated(queryClient))
  })

  it('offers edit, recompute and delete for a drawn lift but not for an imported one', async () => {
    const lift = {
      sport_group: 'generic',
      segment_type: 'lift',
      segment_type_meta: {},
      effort_count: 0,
      athlete_count: 0,
      ridden_count: 0,
      is_favorite: false,
      visibility: 'private',
      created_by: 'user-1',
      created_at: '2026-05-22T00:00:00Z',
      bidirectional: false,
    }
    mocks.fetchSegments.mockResolvedValue({
      segments: [
        { ...lift, id: 'drawn', name: 'Drawn lift' },
        { ...lift, id: 'imported', name: 'Imported lift', osm_lift_id: -1 },
      ],
      has_more: false,
    })

    renderSegmentsPage('/segments?segment_types=lift')

    const card = async (name: string) => within((await screen.findByText(name)).closest('.group') as HTMLElement)
    expect((await card('Drawn lift')).getByRole('button', { name: 'Bearbeiten' })).toBeInTheDocument()
    expect((await card('Drawn lift')).getByRole('button', { name: 'Löschen' })).toBeInTheDocument()
    expect((await card('Imported lift')).queryByRole('button', { name: 'Bearbeiten' })).not.toBeInTheDocument()
    expect((await card('Imported lift')).queryByRole('button', { name: 'Löschen' })).not.toBeInTheDocument()
    expect((await card('Drawn lift')).getByTitle('Bestenliste')).toBeInTheDocument()
    expect((await card('Imported lift')).queryByTitle('Bestenliste')).not.toBeInTheDocument()
    expect((await card('Drawn lift')).getByTitle('Matching neu berechnen')).toBeInTheDocument()
    expect((await card('Imported lift')).queryByTitle('Matching neu berechnen')).not.toBeInTheDocument()
  })
})

describe('shouldFetchNextSegmentPage', () => {
  it('only fetches when the sentinel is visible, another page exists, and no page fetch is running', () => {
    expect(
      shouldFetchNextSegmentPage({
        isIntersecting: true,
        hasNextPage: true,
        isFetchingNextPage: false,
      }),
    ).toBe(true)

    expect(
      shouldFetchNextSegmentPage({
        isIntersecting: false,
        hasNextPage: true,
        isFetchingNextPage: false,
      }),
    ).toBe(false)

    expect(
      shouldFetchNextSegmentPage({
        isIntersecting: true,
        hasNextPage: false,
        isFetchingNextPage: false,
      }),
    ).toBe(false)

    expect(
      shouldFetchNextSegmentPage({
        isIntersecting: true,
        hasNextPage: true,
        isFetchingNextPage: true,
      }),
    ).toBe(false)
  })
})
