import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueTransition } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { offeredDevicePolicy } from '@/lib/valueCheckFormat'
import { ValueCheckNotice } from './ValueCheckNotice'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

// ── Synthetic fixtures (shaped after the motivating cases: distance
// 11 425 m imported vs. 16 356 m from GPS; elevation 106/238 m imported vs.
// 733/842 m recorded) ─────────────────────────────────────────────────────

const ACTIVITY_ID = 'act-0001'
const DEVICE_ID = 'dev-0001'
const SIBLING_ID = 'act-0002'

function metric(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 11425,
    file_value: 11425,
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

const GPS_CANDIDATE = { source: 'gps' as const, value: 16356, quality: { tier: 'good' as const } }

function distanceAuto(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return metric({
    effective_source: 'gps',
    effective_value: 16356,
    candidates: [GPS_CANDIDATE],
    verdict: 'impossible',
    reason_code: 'dist_frozen',
    reason_params: { frozen_points: 884, frozen_distance_m: 4500 },
    decision: { source: 'gps', origin: 'auto' },
    review_state: 'open',
    ...overrides,
  })
}

function distanceHint(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return metric({
    candidates: [GPS_CANDIDATE],
    suggested: { source: 'gps' },
    verdict: 'notable',
    reason_code: 'dist_differs',
    reason_params: { file_value: 11425, candidate_value: 16356 },
    review_state: 'open',
    ...overrides,
  })
}

function elevation(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return metric({
    effective_value: 106,
    effective_loss_value: 238,
    file_value: 106,
    file_loss_value: 238,
    ...overrides,
  })
}

function check(overrides: Partial<ValueCheck> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric(),
    elevation: elevation(),
    moving_time: metric({ effective_value: 9973, file_value: 9973, file_origin: 'stream_min' }),
    ...overrides,
  }
}

function transition(overrides: Partial<ValueTransition> = {}): ValueTransition {
  return {
    target_source: 'dem',
    clear: false,
    state: 'pending',
    failed_code: null,
    requested_at: '2026-01-02T10:00:00Z',
    ...overrides,
  }
}

function activity(overrides: Partial<Activity> = {}): Activity {
  return {
    id: ACTIVITY_ID,
    user_id: 'user-1',
    title: 'Synthetic hike',
    sport_type: 'hiking',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    is_indoor: false,
    exclude_from_heatmap: false,
    exclude_from_stats: false,
    started_at: '2026-01-02T08:00:00Z',
    elapsed_time_s: 20000,
    distance_m: 16356,
    elevation_gain_m: 733,
    elevation_loss_m: 842,
    tags: [],
    visibility: 'private',
    enrichment_status: 'complete',
    needs_classification: false,
    has_gps: true,
    created_at: '2026-01-02T12:00:00Z',
    updated_at: '2026-01-02T12:00:00Z',
    recording_device_id: DEVICE_ID,
    ...overrides,
  }
}

function group(): RecordingGroup {
  const member = (id: string, name: string | null) => ({
    activity_id: id,
    is_fused: false,
    fusion_source_count: 1,
    is_primary: id === ACTIVITY_ID,
    title: 'Synthetic hike',
    title_auto: null,
    started_at: '2026-01-02T08:00:00Z',
    sport_type: 'hiking',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    distance_m: 16300,
    elapsed_time_s: 20000,
    field_richness: 1,
    source_device: null,
    source: null,
    recording_device_name: name,
    original_file_format: 'fit',
    has_gps: true,
    elevation_gain_m: null,
    elevation_loss_m: null,
  })
  return {
    id: 'grp-0001',
    sport_type: 'hiking',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    created_at: '2026-01-02T12:00:00Z',
    confirmed: true,
    members: [member(ACTIVITY_ID, 'Watch A'), member(SIBLING_ID, 'Bike computer B')],
  } as RecordingGroup
}

// ── API stub ────────────────────────────────────────────────────────────────

interface Call {
  path: string
  method: string
  body?: unknown
  headers?: Record<string, string>
}

let calls: Call[]
let rules: { metric: string; policy: string }[]
let decisionResult: ValueCheck
let jobCounts = { auto: 0, device_rule: 0, hints: 0, removals: 0 }

function route(path: string, opts: { method?: string; body?: unknown; headers?: Record<string, string> } = {}) {
  const method = opts.method ?? 'GET'
  calls.push({ path, method, body: opts.body, headers: opts.headers })
  if (path === `/hardware/${DEVICE_ID}/value-rules` && method === 'GET') return Promise.resolve({ rules })
  if (path.startsWith(`/hardware/${DEVICE_ID}/value-rules/`) && method === 'PUT') {
    return Promise.resolve({ metric: path.split('/').pop(), policy: (opts.body as { policy: string }).policy })
  }
  if (path === `/hardware/${DEVICE_ID}/value-rules/apply`) {
    const dry = (opts.body as { dry_run: boolean }).dry_run
    return Promise.resolve({ job_id: dry ? 'job-dry' : 'job-apply', activities: 12 })
  }
  if (path.startsWith('/value-jobs/')) {
    const id = path.split('/').pop()
    return Promise.resolve({
      id,
      job_type: 'value_check',
      status: 'completed',
      progress_current: 12,
      progress_total: 12,
      error: null,
      value_check: { dry_run: id === 'job-dry', processed: 12, changed: 5, errors: 0, activities: jobCounts },
    })
  }
  if (path.includes('/value-decisions/')) return Promise.resolve(decisionResult)
  if (path.includes('/value-check')) return Promise.resolve({ value_check: decisionResult })
  return Promise.reject(new Error(`unexpected request ${method} ${path}`))
}

function renderNotice(vc: ValueCheck, act: Activity = activity(), recordingGroup: RecordingGroup | null = null) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <ValueCheckNotice activity={act} valueCheck={vc} recordingGroup={recordingGroup} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const decisionCalls = () => calls.filter(c => c.path.includes('/value-decisions/'))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  calls = []
  rules = []
  jobCounts = { auto: 0, device_rule: 0, hints: 0, removals: 0 }
  decisionResult = check()
  mocks.apiClient.mockReset()
  mocks.apiClient.mockImplementation(route)
  mocks.addToast.mockReset()
})

describe('ValueCheckNotice entries', () => {
  it('renders nothing without open items', () => {
    const { container } = renderNotice(check())
    expect(container).toBeEmptyDOMElement()
  })

  it('frames all entries in one notice, tinted only when they share a state', () => {
    const { unmount } = renderNotice(check({ distance: distanceHint() }))
    expect(screen.getByRole('list')).toHaveClass('bg-amber-50')
    unmount()
    renderNotice(check({ distance: distanceHint(), moving_time: distanceAuto() }))
    const list = screen.getByRole('list')
    expect(within(list).getAllByRole('listitem')).toHaveLength(2)
    expect(list).toHaveClass('bg-neutral-50')
    // One filled accent button per entry at most.
    for (const item of within(list).getAllByRole('listitem')) {
      expect(item.querySelectorAll('button.bg-accent-DEFAULT').length).toBeLessThanOrEqual(1)
    }
  })

  it('shows an automatic correction with reason and its actions', () => {
    renderNotice(check({ distance: distanceAuto() }))
    expect(screen.getByText(/Distance corrected automatically: 11\.4 km → 16\.4 km/)).toBeInTheDocument()
    expect(screen.getByText(/over 884 recorded points while the position changed by 4\.5 km/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Confirm' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Undo' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Details' })).toBeInTheDocument()
  })

  it('titles a device-rule correction and shows the descent as a second line', () => {
    renderNotice(
      check({
        elevation: elevation({
          effective_source: 'recording',
          effective_value: 733,
          effective_loss_value: 842,
          verdict: 'notable',
          reason_code: 'elev_gain_differs',
          reason_params: { file_value: 106, candidate_value: 733 },
          decision: { source: 'recording', origin: 'device_rule', rule_device_id: DEVICE_ID },
          review_state: 'open',
        }),
      }),
    )
    expect(screen.getByText(/Elevation.* corrected by a device rule: 106 m → 733 m/)).toBeInTheDocument()
    expect(screen.getByText('Descent: 238 m → 842 m')).toBeInTheDocument()
  })

  it('Confirm acknowledges with the metric version as If-Match', async () => {
    renderNotice(check({ distance: distanceAuto({ version: 7 }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/acknowledge`,
      method: 'POST',
      headers: { 'If-Match': '7' },
    })
  })

  it('shows the unknown imported value', () => {
    renderNotice(check({ distance: distanceAuto({ file_value: null, file_origin: null }) }))
    expect(
      screen.getByText(/Imported value unknown \(corrected before the value check\) → 16\.4 km/),
    ).toBeInTheDocument()
  })

  it('renders a hint with an impossible verdict and no decision', () => {
    renderNotice(
      check({
        distance: distanceHint({
          verdict: 'impossible',
          reason_code: 'dist_lower_bound',
          reason_params: { file_value: 11425, lower_bound_m: 13000 },
        }),
      }),
    )
    const entry = screen.getByRole('listitem')
    expect(within(entry).getByText(/Distance looks implausible: 11\.4 km, suggested 16\.4 km/)).toBeInTheDocument()
    expect(within(entry).getByText('Good')).toBeInTheDocument()
    expect(within(entry).getByRole('button', { name: 'Apply' })).toBeInTheDocument()
    expect(within(entry).getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
  })

  it('hides Apply when nothing is suggested', () => {
    renderNotice(check({ distance: distanceHint({ suggested: null }) }))
    expect(screen.getByText('Distance looks implausible: 11.4 km')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
  })

  it('Ignore issues exactly one PUT of the imported value', async () => {
    renderNotice(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      method: 'PUT',
      body: { source: 'file' },
    })
    await new Promise(r => setTimeout(r, 20))
    expect(decisionCalls()).toHaveLength(1)
    expect(calls.some(c => c.path.endsWith('/acknowledge'))).toBe(false)
  })

  it('shows a pending transition as one spinner line without actions', () => {
    renderNotice(check({ moving_time: metric({ transition: transition({ target_source: 'recording' }) }) }))
    expect(screen.getByText('Moving time is being changed …')).toBeInTheDocument()
    expect(screen.queryAllByRole('button')).toHaveLength(0)
  })

  it('a pending split shows one line, no fallback entry and no actions', () => {
    renderNotice(
      check({
        elevation: elevation({
          decision: { source: 'dem', origin: 'user' },
          fallback: true,
          reason_code: 'dem_unavailable',
          review_state: 'open',
          dem_availability: { available: true, applied: false },
          split_pending: true,
          transition: transition({
            split: { split_at: '2026-01-02T10:00:00Z', new_activity_id: SIBLING_ID, done: false },
          }),
        }),
      }),
    )
    expect(screen.getAllByRole('listitem')).toHaveLength(1)
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
    expect(screen.queryByText(/chosen source not available/)).not.toBeInTheDocument()
    expect(screen.queryAllByRole('button')).toHaveLength(0)
  })

  it('a split that failed before splitting links to the editor and offers no retry', () => {
    renderNotice(
      check({
        elevation: elevation({
          transition: transition({
            state: 'failed',
            failed_code: 'parse_failed',
            split: { split_at: '2026-01-02T10:00:00Z', new_activity_id: SIBLING_ID, done: false },
          }),
        }),
      }),
    )
    expect(screen.getByText('Split failed, the activity is unchanged')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Open in editor' })).toHaveAttribute(
      'href',
      `/activities/${ACTIVITY_ID}/edit`,
    )
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()
  })

  it('a split that failed after splitting re-applies the elevation model and links part 2', async () => {
    renderNotice(
      check({
        elevation: elevation({
          version: 4,
          transition: transition({
            state: 'failed',
            failed_code: 'coverage_partial',
            split: { split_at: '2026-01-02T10:00:00Z', new_activity_id: SIBLING_ID, done: true },
          }),
        }),
      }),
    )
    expect(screen.getByText(/Split done, but the elevation model/)).toBeInTheDocument()
    expect(screen.getByText(/does not cover the whole route/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Open part 2' })).toHaveAttribute('href', `/activities/${SIBLING_ID}`)
    fireEvent.click(screen.getByRole('button', { name: 'Apply elevation model again' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/elevation`,
      method: 'PUT',
      body: { source: 'dem' },
    })
  })

  it('a failed transition retries its target, or the clear', async () => {
    renderNotice(
      check({
        elevation: elevation({ transition: transition({ state: 'failed', failed_code: 'coverage_partial' }) }),
        moving_time: metric({ transition: transition({ state: 'failed', clear: true, target_source: null }) }),
      }),
    )
    expect(screen.getByText('Elevation could not be changed', { exact: false })).toBeInTheDocument()
    const [elevRetry, movingRetry] = screen.getAllByRole('button', { name: 'Try again' })
    fireEvent.click(elevRetry)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'dem' } })
    fireEvent.click(movingRetry)
    await waitFor(() => expect(decisionCalls()).toHaveLength(2))
    expect(decisionCalls()[1]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/moving_time`,
      method: 'DELETE',
    })
  })

  it('a DEM fallback offers Confirm and, when available, re-applying the model', () => {
    renderNotice(
      check({
        elevation: elevation({
          decision: { source: 'dem', origin: 'user' },
          fallback: true,
          reason_code: 'dem_unavailable',
          review_state: 'open',
          dem_availability: { available: true, applied: false },
        }),
      }),
    )
    expect(screen.getByText(/chosen source not available, imported value applies/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Confirm' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Apply elevation model again' })).toBeInTheDocument()
  })

  it('a fallback without DEM availability offers no re-apply', () => {
    renderNotice(
      check({
        elevation: elevation({
          decision: { source: 'dem', origin: 'user' },
          fallback: true,
          reason_code: 'dem_unavailable',
          review_state: 'open',
          dem_availability: { available: false, applied: false, reason: 'coverage_partial', coverage_pct: 82 },
        }),
      }),
    )
    expect(screen.queryByRole('button', { name: 'Apply elevation model again' })).not.toBeInTheDocument()
  })

  it('notes that the values include the subtracted lift distance', () => {
    renderNotice(check({ distance: distanceAuto() }), activity({ lift_distance_m: 2500 }))
    expect(screen.getByText('Values include the lift section; the figures above subtract 2.5 km.')).toBeInTheDocument()
  })

  it('omits the lift note when lift subtraction is off', () => {
    renderNotice(
      check({ distance: distanceAuto() }),
      activity({ lift_distance_m: 2500, exclude_lift_subtraction: true }),
    )
    expect(screen.queryByText(/lift section/)).not.toBeInTheDocument()
  })

  it('shows the recompute line without entries', () => {
    renderNotice(check({ recompute_pending: true }))
    expect(screen.getByText(/Derived values .* are being recomputed/)).toBeInTheDocument()
  })
})

describe('ValueCheckNotice details', () => {
  it('lists the imported value and the candidates, names the group member and marks the effective one', () => {
    renderNotice(
      check({
        distance: distanceAuto({
          candidates: [
            GPS_CANDIDATE,
            { source: 'group', source_activity_id: SIBLING_ID, value: 16300, quality: { tier: 'fair' } },
          ],
        }),
      }),
      activity(),
      group(),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Details' }))
    const table = screen.getByRole('table')
    expect(within(table).getByText('Reported by the recording device')).toBeInTheDocument()
    expect(within(table).getByText('Bike computer B')).toBeInTheDocument()
    expect(within(table).getByText('Value of the matching recording')).toBeInTheDocument()
    const current = table.querySelector('tr[aria-current="true"]')
    expect(current).not.toBeNull()
    expect(within(current as HTMLElement).getByText('GPS recording')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Hide details' })).toHaveAttribute('aria-expanded', 'true')
  })

  it('names the moving-time method of a candidate', () => {
    renderNotice(
      check({
        moving_time: metric({
          effective_value: 9973,
          file_value: 9973,
          file_origin: 'stream_min',
          candidates: [
            { source: 'recording', value: 17908, method: 'displacement', quality: { tier: 'good', reasons: [] } },
          ],
          suggested: { source: 'recording' },
          verdict: 'notable',
          reason_code: 'moving_differs',
          reason_params: { file_value: 9973, candidate_value: 17908 },
          review_state: 'open',
        }),
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Details' }))
    expect(screen.getByText(fileMethodText())).toBeInTheDocument()
  })
})

function fileMethodText(): string {
  return i18n.t('valueCheck.movingMethod.displacement')
}

describe('device-rule offer', () => {
  it('matrix: natural source → strict, group/dem → none, ignore notable → trust, ignore impossible → none, undo → trust', () => {
    expect(offeredDevicePolicy('distance', { kind: 'choose', source: 'gps' })).toBe('strict')
    expect(offeredDevicePolicy('elevation', { kind: 'choose', source: 'recording' })).toBe('strict')
    expect(offeredDevicePolicy('moving_time', { kind: 'choose', source: 'recording' })).toBe('strict')
    expect(offeredDevicePolicy('distance', { kind: 'choose', source: 'group' })).toBeNull()
    expect(offeredDevicePolicy('elevation', { kind: 'choose', source: 'dem' })).toBeNull()
    expect(offeredDevicePolicy('distance', { kind: 'choose', source: 'file' })).toBeNull()
    expect(offeredDevicePolicy('distance', { kind: 'ignore', verdict: 'notable' })).toBe('trust')
    expect(offeredDevicePolicy('distance', { kind: 'ignore', verdict: 'impossible' })).toBeNull()
    expect(offeredDevicePolicy('distance', { kind: 'ignore', verdict: 'impossible_unverified' })).toBeNull()
    expect(offeredDevicePolicy('distance', { kind: 'undo' })).toBe('trust')
  })

  it('offers strict after applying the GPS suggestion', async () => {
    renderNotice(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    expect(await screen.findByText(/Apply this correction to all future activities/)).toBeInTheDocument()
  })

  it('offers nothing after applying a group suggestion', async () => {
    renderNotice(
      check({
        distance: distanceHint({
          candidates: [{ source: 'group', source_activity_id: SIBLING_ID, value: 16300, quality: { tier: 'good' } }],
          suggested: { source: 'group', source_activity_id: SIBLING_ID },
          reason_code: 'dist_group_evidence',
          reason_params: { file_value: 11425, sibling_value: 16300 },
        }),
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0].body).toEqual({ source: 'group', source_activity_id: SIBLING_ID })
    await new Promise(r => setTimeout(r, 20))
    expect(screen.queryByText(/all future activities/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('offers trust after ignoring a notable hint', async () => {
    renderNotice(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
  })

  it('offers nothing after ignoring an impossible hint', async () => {
    renderNotice(check({ distance: distanceHint({ verdict: 'impossible_unverified' }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await new Promise(r => setTimeout(r, 20))
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('offers trust after undoing an automatic correction', async () => {
    renderNotice(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'file' } })
  })

  it('offers nothing without a recording device', async () => {
    renderNotice(check({ distance: distanceAuto() }), activity({ recording_device_id: null }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await new Promise(r => setTimeout(r, 20))
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('offers nothing when the device already has that rule for the metric', async () => {
    rules = [{ metric: 'distance', policy: 'trust' }]
    renderNotice(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.some(c => c.path === `/hardware/${DEVICE_ID}/value-rules`)).toBe(true))
    await new Promise(r => setTimeout(r, 20))
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('says that accepting replaces the device rule of another policy for the metric', async () => {
    rules = [{ metric: 'distance', policy: 'strict' }]
    renderNotice(check({ distance: distanceAuto({ decision: { source: 'gps', origin: 'device_rule' } }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    expect(screen.getByText("This replaces the device's current rule for this value (Strict).")).toBeInTheDocument()
  })

  it('mentions no replacement when the device has no rule for the metric', async () => {
    rules = [{ metric: 'elevation', policy: 'strict' }]
    renderNotice(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    expect(screen.queryByText(/replaces the device's current rule/)).not.toBeInTheDocument()
  })

  it('dismiss hides the offer for this metric', async () => {
    renderNotice(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    fireEvent.click(await screen.findByRole('button', { name: 'No, thanks' }))
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('accepting creates the rule and shows the dry-run counts in a dialog, then applies', async () => {
    jobCounts = { auto: 0, device_rule: 3, hints: 2, removals: 1 }
    renderNotice(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))

    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('3 activities will be corrected by the rule')).toBeInTheDocument()
    expect(screen.getByText('2 activities will get a hint')).toBeInTheDocument()
    expect(screen.getByText('1 activity will be reset to the imported value')).toBeInTheDocument()
    expect(screen.queryByText(/corrected automatically/)).not.toBeInTheDocument()
    expect(
      calls.find(c => c.method === 'PUT' && c.path === `/hardware/${DEVICE_ID}/value-rules/distance`)?.body,
    ).toEqual({ policy: 'strict' })
    expect(calls.find(c => c.path.endsWith('/value-rules/apply'))?.body).toEqual({ dry_run: true })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Apply' }))
    expect(await screen.findByText('The rule has been applied.')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(calls.filter(c => c.path.endsWith('/value-rules/apply')).map(c => c.body)).toEqual([
      { dry_run: true },
      { dry_run: false },
    ])
  })
})
