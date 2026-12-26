import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, useLocation, useNavigationType } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck, ValueMetricState } from '@/api/valueCheck'
import { clearToken, setToken } from '@/lib/auth'
import { i18n } from '@/i18n/i18n'
import { recordingGroup, recordingMember } from '@/test/recordingGroup'
import ActivityOverview from './ActivityOverview'

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn(), removeToast: vi.fn(), clearGroup: vi.fn() }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/components/activity/ActivityContextCard', () => ({ default: () => null }))
vi.mock('@/components/activity/ValueReviewPartsHint', () => ({ ValueReviewPartsHint: () => null }))
// The overflow menu has its own tests; here it stands for its value corrections entry.
vi.mock('@/components/activity/ActivityActionBar', () => ({
  default: ({ onOpenValueSources }: { onOpenValueSources?: () => void }) =>
    onOpenValueSources ? <button onClick={onOpenValueSources}>Menu: correct values</button> : null,
}))

function metric(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 12130,
    file_value: 12130,
    file_origin: 'device_session',
    candidates: [],
    suggested: null,
    verdict: 'plausible',
    reason_code: null,
    decision: null,
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version: 3,
    transition: null,
    split_pending: false,
    ...overrides,
  }
}

const GPS = { source: 'gps' as const, value: 17240, quality: { tier: 'good' as const } }

/** Distance has a hint, elevation was computed from another source, moving time is plain. */
function check(overrides: Partial<ValueCheck> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric({
      candidates: [GPS],
      suggested: { source: 'gps' },
      verdict: 'notable',
      reason_code: 'dist_differs',
      reason_params: { file_value: 12130, candidate_value: 17240 },
      review_state: 'open',
    }),
    elevation: metric({
      effective_source: 'recording',
      effective_value: 745,
      file_value: 120,
      decision: { source: 'recording', origin: 'user' },
      candidates: [{ source: 'recording', value: 745, loss_value: 855, quality: { tier: 'good' } }],
    }),
    moving_time: metric({ effective_value: 9973, file_value: 9973 }),
    ...overrides,
  }
}

const ACTIVITY = {
  id: 'act-0001',
  user_id: 'user-1',
  title: 'Synthetic hike',
  sport_type: 'hiking',
  sub_type: null,
  is_electric: false,
  is_virtual: false,
  is_commute: false,
  is_indoor: false,
  started_at: '2026-01-02T08:00:00Z',
  elapsed_time_s: 20000,
  moving_time_s: 9973,
  distance_m: 17240,
  elevation_gain_m: 745,
  elevation_loss_m: 855,
  tags: [],
  visibility: 'private',
  enrichment_status: 'complete',
  needs_classification: false,
  has_gps: true,
  created_at: '2026-01-02T12:00:00Z',
  updated_at: '2026-01-02T12:00:00Z',
  recording_device_id: null,
} as Activity

function LocationProbe() {
  const location = useLocation()
  const type = useNavigationType()
  return (
    <output data-testid="location">
      {location.pathname}|{location.hash}|{type}
    </output>
  )
}

function renderOverview(vc: ValueCheck | null | undefined, entry = '/activities/act-0001') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const tree = (value: ValueCheck | null | undefined) => (
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[entry]}>
        <ActivityOverview activity={ACTIVITY} valueCheck={value} bestEfforts={[]} nearMisses={[]} />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>
  )
  const view = render(tree(vc))
  return { ...view, rerenderWith: (value: ValueCheck | null | undefined) => view.rerender(tree(value)) }
}

const probe = () => screen.getByTestId('location').textContent
const dialog = () => screen.queryByRole('dialog', { name: 'Correct values' })

afterEach(() => {
  clearToken()
  vi.restoreAllMocks()
})

beforeEach(async () => {
  vi.spyOn(globalThis, 'fetch').mockRejectedValue(new Error('no requests expected'))
  await i18n.changeLanguage('en')
})

describe('ActivityOverview value corrections dialog', () => {
  it('no longer renders the sources inline; the dialog is closed until asked for', () => {
    renderOverview(check())
    expect(dialog()).toBeNull()
    expect(document.querySelector('[data-metric]')).toBeNull()
  })

  it('opens from the overflow menu entry and puts the page state in the URL', () => {
    renderOverview(check())
    fireEvent.click(screen.getByRole('button', { name: 'Menu: correct values' }))
    expect(dialog()).toBeInTheDocument()
    expect(probe()).toBe('/activities/act-0001|#value-check|PUSH')
    // One block per metric with its sources.
    expect(
      within(dialog() as HTMLElement)
        .getAllByRole('heading', { level: 3 })
        .map(h => h.textContent),
    ).toEqual(['Distance', 'Elevation'])
  })

  it('opens from a tile marker at that metric and focuses its group', async () => {
    renderOverview(check())
    fireEvent.click(screen.getByRole('button', { name: 'Value looks implausible' }))
    expect(dialog()).toBeInTheDocument()
    expect(probe()).toContain('#value-check-distance')
    await waitFor(() => expect(document.activeElement).toBe(document.getElementById('value-check-group-distance')))
  })

  it('opens from the source marker of the elevation tile', async () => {
    renderOverview(check())
    fireEvent.click(screen.getByRole('button', { name: 'Computed from the recording' }))
    expect(probe()).toContain('#value-check-elevation')
    await waitFor(() => expect(document.activeElement).toBe(document.getElementById('value-check-group-elevation')))
  })

  it('shows one line under the metrics heading that opens the dialog at the finding', async () => {
    renderOverview(check())
    const heading = screen.getByRole('heading', { name: 'Metrics' })
    const summary = heading.parentElement as HTMLElement
    expect(summary).toHaveTextContent('Distance looks implausible: 12.1 km, suggested 17.2 km')
    fireEvent.click(within(summary).getByRole('button', { name: 'Review' }))
    expect(dialog()).toBeInTheDocument()
    await waitFor(() => expect(document.activeElement).toBe(document.getElementById('value-check-group-distance')))
  })

  it('shows no line and no entry without findings or a value check', () => {
    const { rerenderWith } = renderOverview(check({ distance: metric() }))
    expect(screen.queryByRole('button', { name: 'Review' })).toBeNull()
    rerenderWith(null)
    expect(screen.queryByRole('button', { name: 'Menu: correct values' })).toBeNull()
  })

  it.each([
    ['#value-check', null],
    ['#value-check-corrections', null],
    ['#value-check-elevation', 'elevation'],
    ['#value-check-moving_time', 'moving_time'],
  ])('a link with %s opens the dialog', async (hash, metricName) => {
    renderOverview(check({ moving_time: metric({ candidates: [GPS] }) }), `/activities/act-0001${hash}`)
    expect(dialog()).toBeInTheDocument()
    if (metricName) {
      await waitFor(() =>
        expect(document.activeElement).toBe(document.getElementById(`value-check-group-${metricName}`)),
      )
    }
  })

  it('ignores an unknown hash', () => {
    renderOverview(check(), '/activities/act-0001#value-check-speed')
    expect(dialog()).toBeNull()
  })

  it('waits for the value check before opening from a link, and never opens without one', () => {
    const { rerenderWith } = renderOverview(undefined, '/activities/act-0001#value-check')
    expect(dialog()).toBeNull()
    rerenderWith(check())
    expect(dialog()).toBeInTheDocument()
    rerenderWith(null)
    expect(dialog()).toBeNull()
  })

  it('closes with Escape and the close button; a linked dialog drops the hash in place', async () => {
    renderOverview(check(), '/activities/act-0001#value-check-distance')
    fireEvent.keyDown(screen.getByRole('button', { name: 'Close' }), { key: 'Escape' })
    expect(dialog()).toBeNull()
    expect(probe()).toBe('/activities/act-0001||REPLACE')

    fireEvent.click(screen.getByRole('button', { name: 'Menu: correct values' }))
    expect(dialog()).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(dialog()).toBeNull())
  })

  it('closing a dialog opened from the page steps back over its history entry', async () => {
    renderOverview(check())
    fireEvent.click(screen.getByRole('button', { name: 'Menu: correct values' }))
    expect(probe()).toContain('PUSH')
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(dialog()).toBeNull())
    expect(probe()).toBe('/activities/act-0001||POP')
  })
})

describe('recording origins', () => {
  const grouped = { ...ACTIVITY, recording_group_id: 'pair', distance_m: 12130 }
  const group: RecordingGroup = {
    ...recordingGroup(0),
    id: 'pair',
    user_id: grouped.user_id,
    primary_activity_id: 'other',
    members: [
      {
        ...recordingMember(1),
        activity_id: 'other',
        distance_m: 12130,
        recording_device_name: 'Watch',
        source_device: 'Old name',
      },
      {
        ...recordingMember(2),
        activity_id: grouped.id,
        distance_m: 12130,
        recording_device_name: 'Watch',
        fusion_source_count: 2,
      },
      { ...recordingMember(3), source_device: null, activity_id: 'third', title: 'Private title' },
    ],
  }
  const fromOther = metric({
    effective_source: 'group',
    decision: { source: 'group', source_activity_id: 'other', origin: 'user' },
  })
  const vc = check({
    distance: fromOther,
    elevation: { ...fromOther, effective_value: 745, effective_loss_value: 855 },
  })
  function show(activity: Activity, value: ValueCheck | null, recordings: RecordingGroup | null = group) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const tree = (next: ValueCheck | null) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ActivityOverview
            activity={activity}
            activeActivityId={activity.id}
            recordingGroup={recordings}
            valueCheck={next}
            bestEfforts={[]}
            nearMisses={[]}
          />
        </MemoryRouter>
      </QueryClientProvider>
    )
    const view = render(tree(value))
    return { client, change: (next: ValueCheck | null) => view.rerender(tree(next)) }
  }

  it('credits the opened secondary, ties identical totals to the decision and distinguishes both elevation methods', () => {
    show({ ...grouped, lift_distance_m: 120, lift_descent_m: 55 }, vc)
    expect(screen.getByText('Open recording · Watch (2)')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Watch (2)' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByText('Recording 3')).toBeInTheDocument()
    expect(screen.queryByText('Private title')).toBeNull()
    expect(screen.getByText('Cleaned GPS track · Watch (1)')).toBeInTheDocument()
    expect(screen.getByText('Confirmed file value · Watch (1)')).toBeInTheDocument()
    expect(
      screen.getByText('Watch (1) · Imported descent, possibly supplemented, or calculated if missing'),
    ).toBeInTheDocument()
    expect(screen.getAllByText('Excluding lift rides')).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Correct values: Ascent' }))
    const panel = within(screen.getByRole('dialog'))
    expect(panel.getAllByText('Watch (1)')).toHaveLength(2)
    expect(panel.getAllByText('Reported by the recording device')).toHaveLength(1)
  })

  it('reserves generated labels even when custom names include recording numbers', () => {
    const names = [null, 'Watch', 'Watch (2) (6)', 'Watch', 'Recording 1', 'Watch (2)']
    const members = names.map((recording_device_name, i) => ({
      ...recordingMember(i + 1),
      activity_id: i === 1 ? grouped.id : `other-${i}`,
      recording_device_name,
      source_device: null,
    }))
    show(grouped, null, { ...group, members })
    for (const name of [
      'Recording 1',
      'Watch (2)',
      'Watch (2) (6) (3)',
      'Watch (4)',
      'Recording 1 (5)',
      'Watch (2) (6)',
    ]) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument()
    }
  })

  it.each([
    [null, null, null, 'Unknown', 'Unknown'],
    ['device_session', null, null, 'Unknown', 'Unknown'],
    [null, 745, 855, 'Unknown', 'Unknown'],
    ['device_session', 745, null, 'Imported value', 'Unknown'],
    ['device_session', null, 855, 'Unknown', 'Imported value'],
    ['device_session', 745, 855, 'Imported value', 'Imported value'],
  ] as const)(
    'checks imported gain and loss separately on fallback (%s, %s, %s)',
    (file_origin, file_value, file_loss_value, gain, loss) => {
      const elevation = metric({
        file_origin,
        file_value,
        file_loss_value,
        fallback: true,
        effective_value: 745,
        effective_loss_value: 855,
        decision: { source: 'recording', origin: 'user' },
        candidates: check().elevation.candidates,
      })
      show(grouped, { ...vc, elevation })
      expect(screen.getByText('Ascent').parentElement?.parentElement).toHaveTextContent(gain)
      expect(screen.getByText('Descent').parentElement?.parentElement).toHaveTextContent(loss)
      fireEvent.click(screen.getByRole('button', { name: 'Correct values: Ascent' }))
      const panel = within(document.getElementById('value-check-group-elevation')!)
      const known = gain !== 'Unknown' || loss !== 'Unknown'
      expect(panel.getByText(known ? 'Imported value' : i18n.t('valueCheck.source.fileUnknown'))).toBeInTheDocument()
      expect(panel.queryByText('Reported by the recording device')).toBeNull()
    },
  )

  it('keeps the descent alone correctable and never gives it the ascent method', () => {
    show({ ...grouped, elevation_gain_m: null }, vc)
    expect(screen.queryByText(/Confirmed file value/)).toBeNull()
    expect(screen.getByText(/Imported descent/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Correct values: Descent' }))
    expect(dialog()).toBeInTheDocument()
  })

  it('ignores candidates, pending changes, failed targets, fallback decisions, self and stale or inconsistent evidence', () => {
    const { change } = show(grouped, vc)
    const source = () => screen.queryByText(/Cleaned GPS track/)
    const transition = { target_source: 'group' as const, clear: false, requested_at: 'now', failed_code: null }
    for (const distance of [
      metric({ suggested: { source: 'group', source_activity_id: 'other' } }),
      { ...fromOther, transition: { ...transition, state: 'pending' as const } },
      { ...fromOther, effective_source: 'file' as const, fallback: true },
      { ...fromOther, decision: null },
      { ...fromOther, effective_value: 12130.01 },
      ...['absent', grouped.id].map(source_activity_id => ({
        ...fromOther,
        decision: { ...fromOther.decision!, source_activity_id },
      })),
    ]) {
      change({ ...vc, distance })
      expect(source()).toBeNull()
    }
    for (const check of [null, { ...vc, stale: true }, { ...vc, recompute_pending: true }]) {
      change(check)
      expect(source()).toBeNull()
    }
    change({ ...vc, distance: { ...fromOther, transition: { ...transition, state: 'failed' } } })
    expect(source()).toBeInTheDocument()
    change({ ...vc, distance: metric() })
    expect(source()).toBeNull()
  })

  it('keeps distinct tabs and correction candidates during a group refresh and after a failed read', async () => {
    const candidates = ['other', 'third'].map(source_activity_id => ({
      ...GPS,
      source: 'group' as const,
      source_activity_id,
      value: 12130,
    }))
    const { client } = show(grouped, { ...vc, distance: { ...fromOther, candidates } })
    const queryKey = ['recording-group', group.id]
    act(() => {
      client.setQueryData(queryKey, group)
    })
    const checkNames = () => {
      expect(screen.queryByText(/Cleaned GPS track/)).toBeNull()
      for (const name of ['Watch (1)', 'Watch (2)', 'Recording 3']) {
        expect(screen.getByRole('button', { name })).toBeInTheDocument()
      }
      fireEvent.click(screen.getByRole('button', { name: 'Correct values: Distance' }))
      const options = within(document.getElementById('value-check-group-distance')!)
      expect(options.getByText('Watch (1)')).toBeInTheDocument()
      expect(options.getByText('Recording 3')).toBeInTheDocument()
      expect(options.queryByText('Reported by the recording device')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    }
    await act(() => client.invalidateQueries({ queryKey, refetchType: 'none' }))
    checkNames()
    await act(() =>
      client.prefetchQuery({
        queryKey,
        queryFn: async () => {
          throw new Error('unavailable')
        },
      }),
    )
    checkNames()
    act(() => {
      client.setQueryData(queryKey, group)
    })
    expect(screen.getByText('Cleaned GPS track · Watch (1)')).toBeInTheDocument()
  })

  it('withholds cached evidence during invalidation, on errors and on version disagreement', async () => {
    const detail = { ...grouped, value_check: vc }
    const { client, change } = show(detail, vc)
    const source = () => screen.queryByText(/Cleaned GPS track/)
    expect(source()).toBeInTheDocument()
    for (const [key, data] of [
      [['activity', grouped.id], detail],
      [['activity-value-check', grouped.id], vc],
      [['recording-group', group.id], group],
    ] as const) {
      act(() => {
        client.setQueryData(key, data)
      })
      await act(() => client.invalidateQueries({ queryKey: key, refetchType: 'none' }))
      expect(source()).toBeNull()
      await act(() =>
        client.prefetchQuery({
          queryKey: key,
          queryFn: async () => {
            throw new Error('unavailable')
          },
        }),
      )
      expect(source()).toBeNull()
      expect(screen.getAllByText('Unknown').length).toBeGreaterThan(0)
      act(() => {
        client.setQueryData(key, data)
      })
      expect(source()).toBeInTheDocument()
    }
    act(() => client.removeQueries({ queryKey: ['activity-value-check'] }))
    change({ ...vc, distance: { ...fromOther, version: 4 } })
    expect(source()).toBeNull()
    expect(screen.getByText('Unknown')).toBeInTheDocument()
  })

  it.each([null, undefined, 0])('distinguishes a missing distance from a supplied zero (%s)', distance_m => {
    show({ ...grouped, distance_m } as Activity, { ...vc, distance: { ...fromOther, effective_value: 0 } })
    expect(!!screen.queryByText('Value missing')).toBe(distance_m == null)
    expect(!!screen.queryByText(/Cleaned GPS track/)).toBe(distance_m === 0)
  })

  it('keeps the recording heading on a multisport parent, with no attributed discipline totals', () => {
    show({ ...grouped, sport_type: 'multisport' }, null)
    expect(screen.getByText('Open recording · Watch (2)')).toBeInTheDocument()
    expect(screen.queryByText('Distance')).toBeNull()
  })

  it('keeps verified methods on a merge and checks the descent independently', () => {
    show(
      { ...grouped, source: 'fusion', recording_group_id: null },
      check({
        distance: metric({ effective_source: 'gps' }),
        elevation: metric({ effective_source: 'dem', effective_value: 745, effective_loss_value: 854 }),
        moving_time: metric({ effective_source: 'recording', effective_value: 9973 }),
      }),
      null,
    )
    expect(screen.getByText(i18n.t('valueCheck.source.gps'))).toBeInTheDocument()
    expect(screen.getByText(i18n.t('valueCheck.source.dem'))).toBeInTheDocument()
    expect(screen.getByText('Unknown')).toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('does not claim a parser method for imported totals in a merge, including in the dialog', () => {
    show(
      { ...grouped, source: 'fusion', recording_group_id: null },
      check({
        distance: metric({ file_origin: 'parser_derived', candidates: [GPS] }),
        elevation: metric({ effective_value: 745, effective_loss_value: 855 }),
        moving_time: metric({ effective_source: 'recording', effective_value: 9973 }),
      }),
      null,
    )
    expect(screen.getByText('Combined')).toBeInTheDocument()
    expect(screen.getAllByText('Unknown')).toHaveLength(3)
    expect(screen.getByText(i18n.t('valueCheck.source.recordingMovingTime'))).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Correct values: Distance' }))
    expect(within(screen.getByRole('dialog')).getByText('Unknown')).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('valueCheck.fileOrigin.parser_derived'))).toBeNull()
  })
})

describe('saved merge selections', () => {
  function delayedResponse() {
    let resolve!: (response: Response) => void
    const promise = new Promise<Response>(done => {
      resolve = done
    })
    return { promise, resolve }
  }

  const id = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`
  const pair = (field_key: string, n: number) => ({ field_key, source_id: id(n) })
  const merged: Activity = { ...ACTIVITY, id: id(0), source: 'fusion', avg_heart_rate: 144 }
  const source = (n: number, name?: string) => ({ ...ACTIVITY, id: id(n), recording_device_name: name })
  const toggle = () => fireEvent.click(screen.getByRole('button', { name: 'Selected at merge' }))
  function view(
    activity: Activity,
    group?: RecordingGroup,
    client = new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 0 } } }),
  ) {
    const tree = (item: Activity) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ActivityOverview activity={item} recordingGroup={group} bestEfforts={[]} nearMisses={[]} />
        </MemoryRouter>
      </QueryClientProvider>
    )
    const rendered = render(tree(activity))
    return { client, change: (next: Activity) => rendered.rerender(tree(next)) }
  }
  function choice(key: string) {
    return screen.getByText(key, { selector: 'dt' }).nextElementSibling
  }
  it('uses the seven saved series, confirmed members and cached details, without attributing the average', () => {
    const group = recordingGroup(3)
    group.members[0] = { ...recordingMember(1), activity_id: id(0), is_fused: true }
    group.members[1] = { ...recordingMember(2), activity_id: id(1), source_device: null }
    group.members[2] = { ...recordingMember(3), activity_id: id(2), recording_device_name: 'Watch' }
    const client = new QueryClient()
    client.setQueryData(['activity', id(3)], source(3, 'Watch'))
    client.setQueryData(['activity', id(4)], {
      ...source(4, 'Old name'),
      source: 'fusion',
      fusion_memberships: [pair('hr', 6)],
    })
    view(
      {
        ...merged,
        source: 'upload',
        recording_group_id: group.id,
        fusion_memberships: [
          pair('hr', 2),
          pair('hr', 2),
          pair('gps', 1),
          pair('gps', 2),
          pair('speed', 3),
          pair('altitude', 4),
          pair('power', 1),
          pair('power', 2),
          pair('_', 5),
          pair('stance_time', 5),
          pair('cadence', 0),
          { field_key: 'temperature', source_id: 'invalid' },
        ],
      },
      group,
      client,
    )
    expect(screen.queryByText('Heart rate')).toBeNull()
    toggle()
    expect(screen.getAllByRole('definition')).toHaveLength(7)
    expect(choice('Heart rate')).toHaveTextContent('Watch (3)')
    expect(choice('Speed')).toHaveTextContent('Watch (4)')
    expect(choice('GPS track')).toHaveTextContent('Combined')
    expect(choice('Elevation profile')).toHaveTextContent('Combined (5)')
    for (const key of ['Power', 'Cadence', 'Temperature']) expect(choice(key)).toHaveTextContent('Unknown')
    expect(screen.getByText(/144/).parentElement).not.toHaveTextContent('Watch')
    expect(screen.getByText(/individual source of the other metrics/)).toBeInTheDocument()
    expect(globalThis.fetch).not.toHaveBeenCalled()
  })

  it('recognizes the fused member without memberships but keeps a contributing recording ordinary', () => {
    const group = recordingGroup(2)
    group.members[0].is_fused = true
    group.members[1].fusion_source_count = 1
    const ordinary = { ...ACTIVITY, id: group.members[1].activity_id, recording_group_id: group.id }
    const { change } = view(ordinary, group)
    expect(screen.queryByRole('button', { name: 'Selected at merge' })).toBeNull()
    change({ ...ordinary, id: group.members[0].activity_id })
    toggle()
    expect(screen.getByText('The individual source of the other metrics is unknown')).toBeInTheDocument()
    expect(screen.queryByRole('definition')).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('reserves slots before replies arrive, shares one request per source, and keeps missing names local', async () => {
    const first = delayedResponse()
    vi.mocked(fetch)
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(Response.json(source(2)))
    view({
      ...merged,
      source: 'upload',
      fusion_memberships: [pair('gps', 2), pair('hr', 1), pair('hr', 1), pair('speed', 2)],
    })
    expect(fetch).not.toHaveBeenCalled()
    toggle()
    expect(await screen.findAllByText('Recording 2')).toHaveLength(2)
    expect(choice('Saved GPS source')).toHaveTextContent('Recording 2')
    first.resolve(Response.json({ ...source(1), title: 'Title only', recording_device_id: id(9) }))
    expect(await screen.findByText('Recording 1')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(id(9))
    expect(fetch).toHaveBeenCalledTimes(2)
    toggle()
    toggle()
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('is silent when collapsed and makes one logical detail request that can renew the session after 401', async () => {
    const token = (iat: number) => `header.${btoa(JSON.stringify({ sub: 'test', iat }))}.signature`
    setToken(token(1))
    vi.mocked(fetch)
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(Response.json({ token: token(2) }))
      .mockResolvedValueOnce(Response.json(source(1, 'Computer')))
    view({ ...merged, fusion_memberships: [pair('hr', 1), pair('power', 1)] })
    expect(fetch).not.toHaveBeenCalled()
    toggle()
    expect(await screen.findAllByText('Computer')).toHaveLength(2)
    expect(fetch).toHaveBeenCalledTimes(3)
    expect(vi.mocked(fetch).mock.calls[0][0]).toBe('/api/v1/activities/' + id(1))
    expect(vi.mocked(fetch).mock.calls[2][0]).toBe(vi.mocked(fetch).mock.calls[0][0])
  })

  it('isolates unavailable, wrong-account and wrong-id answers without automatic retries', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(new Response(null, { status: 404 }))
      .mockResolvedValueOnce(Response.json({ ...source(2, 'Wrong account'), user_id: 'elsewhere' }))
      .mockResolvedValueOnce(Response.json(source(7, 'Wrong id')))
      .mockResolvedValueOnce(Response.json(source(4, 'Verified')))
    const { client } = view({
      ...merged,
      fusion_memberships: [pair('hr', 1), pair('gps', 2), pair('cadence', 3), pair('temperature', 4)],
    })
    toggle()
    await screen.findByText('Verified')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    for (const key of ['Heart rate', 'GPS track', 'Cadence']) expect(choice(key)).toHaveTextContent('Unknown')
    expect(document.body).not.toHaveTextContent('Wrong')
    expect(fetch).toHaveBeenCalledTimes(4)
    await act(() => client.invalidateQueries({ queryKey: ['activity', id(4)] }))
    expect(screen.queryByText('Verified')).toBeNull()
    expect(screen.queryByText(i18n.t('common.loading'))).toBeNull()
    expect(screen.queryByRole('definition')).toBeNull()
    expect(screen.getByText('Unknown', { selector: 'div[id] > p:first-child' })).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(4)
  })

  it('skips all loads above six distinct sources and collapses unknown choices to one line', () => {
    view({
      ...merged,
      fusion_memberships: ['gps', 'hr', 'speed', 'power', 'cadence', 'temperature', 'altitude'].map((key, i) =>
        pair(key, i + 1),
      ),
    })
    toggle()
    expect(screen.queryByRole('definition')).toBeNull()
    expect(screen.getByText('Unknown', { selector: 'div[id] > p:first-child' })).toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalled()
  })

  it.each([{ id: id(8) }, { user_id: 'other' }])(
    'drops late replies when the opened recording changes %o',
    async changeTo => {
      const late = delayedResponse()
      vi.mocked(fetch).mockReturnValueOnce(late.promise)
      const original = { ...merged, fusion_memberships: [pair('gps', 1)] }
      const { client, change } = view(original)
      toggle()
      expect(choice('GPS track')).toHaveTextContent(i18n.t('common.loading'))
      change({ ...merged, ...changeTo, fusion_memberships: [pair('hr', 2)] })
      late.resolve(Response.json(source(1, 'Late reply')))
      await waitFor(() => expect(client.isFetching()).toBe(0))
      expect(screen.queryByText('Late reply')).toBeNull()
      expect(screen.getByRole('button', { name: 'Selected at merge' })).toHaveAttribute('aria-expanded', 'false')
      change(original)
      expect(screen.getByRole('button', { name: 'Selected at merge' })).toHaveAttribute('aria-expanded', 'false')
      expect(screen.queryByText('Late reply')).toBeNull()
      expect(fetch).toHaveBeenCalledTimes(1)
    },
  )
})
