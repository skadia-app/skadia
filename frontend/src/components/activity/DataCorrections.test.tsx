import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act as rtlAct, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueTransition } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { offeredDevicePolicy } from '@/lib/valueCheckFormat'
import { demReasonKey } from '@/lib/valueCheckLabels'
import { DataCorrectionsSection } from './DataCorrections'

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

// ── Synthetic fixtures (an undercounting import: distance
// 12 130 m imported vs. 17 240 m from GPS; elevation 120/250 m imported vs.
// 745/855 m recorded) ─────────────────────────────────────────────────────

const ACTIVITY_ID = 'act-0001'
const DEVICE_ID = 'dev-0001'
const SIBLING_ID = 'act-0002'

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
const GROUP = {
  source: 'group' as const,
  source_activity_id: SIBLING_ID,
  value: 17130,
  quality: { tier: 'fair' as const },
}
const RECORDING = { source: 'recording' as const, value: 745, loss_value: 855, quality: { tier: 'good' as const } }

function elevation(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return metric({
    effective_value: 120,
    effective_loss_value: 250,
    file_value: 120,
    file_loss_value: 250,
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
    distance_m: 17130,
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
let decisionResult: ValueCheck | { job_id: string; status: 'started' }
let jobCounts = { auto: 0, device_rule: 0, hints: 0, new_hints: 0, removals: 0 }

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
  if (path.includes('/value-check')) return Promise.resolve({ value_check: check() })
  return Promise.reject(new Error(`unexpected request ${method} ${path}`))
}

let lastClient: QueryClient

/**
 * Waits until every request of the rendered section has settled and its
 * result is on screen: the decision is answered, the offer (if the code mounts
 * one) has loaded the device rules. Absence assertions follow this instead of
 * a fixed delay, so they cannot pass just because the offer was not there yet.
 */
async function settled() {
  const tick = () =>
    rtlAct(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  await waitFor(() => expect(lastClient.isMutating()).toBe(0))
  await tick()
  await waitFor(() => expect(lastClient.isFetching()).toBe(0))
  await tick()
}

function renderSection(
  vc: ValueCheck | null | undefined,
  act: Activity = activity(),
  recordingGroup: RecordingGroup | null = null,
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  lastClient = qc
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <DataCorrectionsSection activity={act} valueCheck={vc} recordingGroup={recordingGroup} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const decisionCalls = () => calls.filter(c => c.path.includes('/value-decisions/'))
const metricBlock = (m: string) => document.querySelector(`[data-metric="${m}"]`) as HTMLElement

/** Marks an option and applies it with the button below the group. */
function choose(m: string, option: RegExp, apply = 'Apply') {
  fireEvent.click(within(metricBlock(m)).getByRole('radio', { name: option }))
  fireEvent.click(within(metricBlock(m)).getByRole('button', { name: apply }))
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  calls = []
  rules = []
  jobCounts = { auto: 0, device_rule: 0, hints: 0, new_hints: 0, removals: 0 }
  decisionResult = check()
  mocks.apiClient.mockReset()
  mocks.apiClient.mockImplementation(route)
  mocks.addToast.mockReset()
})

describe('DataCorrectionsSection visibility', () => {
  it('renders nothing without a value check', () => {
    expect(renderSection(null).container).toBeEmptyDOMElement()
    expect(renderSection(undefined).container).toBeEmptyDOMElement()
  })

  it('says so when no metric has an option besides the imported value', () => {
    renderSection(check())
    expect(screen.getByText(i18n.t('valueCheck.selector.nothingToChoose'))).toBeInTheDocument()
    expect(document.querySelector('[data-metric]')).toBeNull()
  })

  it('shows only the metrics that have another option', () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }))
    expect(metricBlock('distance')).toBeInTheDocument()
    expect(metricBlock('elevation')).toBeNull()
    expect(metricBlock('moving_time')).toBeNull()
  })

  it('shows a metric with a decision even when no candidate is left', () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'group',
          effective_value: 17130,
          decision: { source: 'group', origin: 'user', source_activity_id: SIBLING_ID },
        }),
      }),
    )
    const radio = within(metricBlock('distance')).getByRole('radio', { name: /Value of the matching recording/ })
    expect(radio).toBeChecked()
  })
})

describe('DataCorrectionsSection options', () => {
  it('lists the imported value and each candidate with value and quality, the effective one selected', () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS, GROUP],
          decision: { source: 'gps', origin: 'auto' },
        }),
      }),
      activity(),
      group(),
    )
    const block = metricBlock('distance')
    const file = within(block).getByRole('radio', { name: /Imported value \(from the device\)/ })
    const gps = within(block).getByRole('radio', { name: /GPS recording/ })
    const grp = within(block).getByRole('radio', { name: /Value of the matching recording/ })
    expect(file).not.toBeChecked()
    expect(gps).toBeChecked()
    expect(grp).not.toBeChecked()
    expect(within(block).getByText('12.1 km')).toBeInTheDocument()
    expect(within(block).getByText('17.2 km')).toBeInTheDocument()
    expect(within(block).getByText('Bike computer B')).toBeInTheDocument()
    expect(within(block).getByText('Good')).toBeInTheDocument()
    expect(within(block).getByText('Fair')).toBeInTheDocument()
  })

  it('shows gain and loss for elevation and the method for moving time', () => {
    renderSection(
      check({
        elevation: elevation({ candidates: [RECORDING] }),
        moving_time: metric({
          effective_value: 9973,
          file_value: 9973,
          candidates: [{ source: 'recording', value: 9000, method: 'device_speed', quality: { tier: 'fair' } }],
        }),
      }),
    )
    const elev = metricBlock('elevation')
    expect(within(elev).getByText('+120 m')).toBeInTheDocument()
    expect(within(elev).getByText('−250 m')).toBeInTheDocument()
    expect(within(elev).getByText('+745 m')).toBeInTheDocument()
    expect(within(elev).getByText('−855 m')).toBeInTheDocument()
    expect(within(metricBlock('moving_time')).getByText('from the device speed')).toBeInTheDocument()
  })

  it('renders an unknown imported value as unknown with a dash', () => {
    renderSection(check({ distance: metric({ file_value: null, file_origin: null, candidates: [GPS] }) }))
    const block = metricBlock('distance')
    expect(within(block).getByRole('radio', { name: /Imported value unknown/ })).toBeChecked()
    expect(within(block).getByText('—')).toBeInTheDocument()
  })

  it('names a group candidate without a known member generically', () => {
    renderSection(check({ distance: metric({ candidates: [GROUP] }) }))
    expect(within(metricBlock('distance')).getByText('Matching recording')).toBeInTheDocument()
  })

  it('notes that values include the lift section', () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }), activity({ lift_distance_m: 2500 }))
    expect(within(metricBlock('distance')).getByText(/Values include the lift section/)).toBeInTheDocument()
  })
})

describe('DataCorrectionsSection elevation model', () => {
  it('greys out the model with the coverage reason as visible text and title', () => {
    renderSection(
      check({
        elevation: elevation({
          dem_availability: { available: false, applied: false, reason: 'coverage_partial', coverage_pct: 82.4 },
        }),
      }),
    )
    const radio = within(metricBlock('elevation')).getByRole('radio', { name: /Elevation model \(DEM\)/ })
    expect(radio).toBeDisabled()
    const reason = screen.getByText('Elevation model not fully loaded for this region (82 %)')
    expect(reason).toBeInTheDocument()
    expect(radio).toHaveAttribute('aria-describedby', reason.id)
    expect(radio.closest('label')).toHaveAttribute('title', 'Elevation model not fully loaded for this region (82 %)')
  })

  it('names only the reason for a model that is not loaded, not that the value is known after applying', () => {
    renderSection(
      check({
        elevation: elevation({
          dem_availability: { available: false, applied: false, reason: 'coverage_none' },
        }),
      }),
    )
    const block = metricBlock('elevation')
    const radio = within(block).getByRole('radio', { name: /Elevation model \(DEM\)/ })
    expect(radio).toBeDisabled()
    expect(within(block).getByText(i18n.t(demReasonKey('coverage_none')))).toBeInTheDocument()
    expect(within(block).queryByText('The value is known once the model has been applied.')).toBeNull()
  })

  it.each(['capability_unavailable', 'not_checked'])('hides the model for %s', reason => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          dem_availability: { available: false, applied: false, reason },
        }),
      }),
    )
    expect(within(metricBlock('elevation')).queryByRole('radio', { name: /Elevation model/ })).toBeNull()
  })

  it('hides the elevation group when the hidden model was its only other option', () => {
    renderSection(
      check({
        elevation: elevation({ dem_availability: { available: false, applied: false, reason: 'not_checked' } }),
      }),
    )
    expect(metricBlock('elevation')).toBeNull()
  })

  it('shows no model value before the model is applied, then selecting it starts the change', async () => {
    decisionResult = { job_id: 'job-1', status: 'started' }
    renderSection(check({ elevation: elevation({ dem_availability: { available: true, applied: false } }) }))
    const block = metricBlock('elevation')
    expect(within(block).getByText('The value is known once the model has been applied.')).toBeInTheDocument()
    fireEvent.click(within(block).getByRole('radio', { name: /Elevation model/ }))
    // Marking the model starts nothing; the button names the background change.
    expect(decisionCalls()).toHaveLength(0)
    fireEvent.click(within(block).getByRole('button', { name: 'Apply elevation model' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'PUT',
      path: `/activities/${ACTIVITY_ID}/value-decisions/elevation`,
      body: { source: 'dem' },
      headers: { 'If-Match': '3' },
    })
  })

  it('while the model is applied, offers the recorded altitude as a switch back without value', async () => {
    decisionResult = { job_id: 'job-1', status: 'started' }
    renderSection(
      check({
        elevation: elevation({
          effective_source: 'dem',
          effective_value: 760,
          effective_loss_value: 860,
          decision: { source: 'dem', origin: 'user' },
          candidates: [{ source: 'dem', value: 760, loss_value: 860, quality: { tier: 'good' } }],
          dem_availability: { available: true, applied: true },
        }),
      }),
    )
    const block = metricBlock('elevation')
    expect(within(block).getByRole('radio', { name: /Elevation model/ })).toBeChecked()
    expect(within(block).getByText('+760 m')).toBeInTheDocument()
    const recording = within(block).getByRole('radio', { name: /Recorded altitude/ })
    expect(recording).toBeEnabled()
    expect(
      within(block).getByText('The recorded altitude is restored; the elevation model is removed in the process.'),
    ).toBeInTheDocument()
    fireEvent.click(recording)
    fireEvent.click(within(block).getByRole('button', { name: 'Restore recorded altitude' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'recording' } })
  })
})

describe('DataCorrectionsSection transitions', () => {
  it('a pending transition disables the group and spins on the target', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          dem_availability: { available: true, applied: false },
          transition: transition({ target_source: 'dem' }),
        }),
      }),
    )
    const block = metricBlock('elevation')
    // Locked, but still focusable so the keyboard focus stays in the group.
    for (const radio of within(block).getAllByRole('radio')) expect(radio).toHaveAttribute('aria-disabled', 'true')
    expect(within(block).getByRole('group')).toHaveAttribute('aria-busy', 'true')
    fireEvent.click(within(block).getByRole('radio', { name: /Recorded altitude/ }))
    expect(within(block).queryByRole('button', { name: 'Apply' })).toBeNull()
    const demRow = within(block)
      .getByRole('radio', { name: /Elevation model/ })
      .closest('label') as HTMLElement
    expect(within(demRow).getByLabelText('Elevation is being changed …')).toBeInTheDocument()
  })

  it('a pending split disables elevation, says so and hides the fallback reason', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          fallback: true,
          review_state: 'open',
          reason_code: 'dem_unavailable',
          split_pending: true,
          transition: transition({
            target_source: 'dem',
            split: { split_at: '2026-01-02T09:00:00Z', new_activity_id: 'act-0003', done: false },
          }),
        }),
      }),
    )
    const block = metricBlock('elevation')
    expect(within(block).getByText('The elevation changes once the split has finished.')).toBeInTheDocument()
    expect(within(block).queryByText(/The elevation model is not available for this activity/)).toBeNull()
    for (const radio of within(block).getAllByRole('radio')) expect(radio).toHaveAttribute('aria-disabled', 'true')
  })

  it('shows the fallback reason otherwise', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          fallback: true,
          review_state: 'open',
          reason_code: 'dem_unavailable',
        }),
      }),
    )
    expect(
      within(metricBlock('elevation')).getByText(
        'The elevation model is not available for this activity; the imported value applies.',
      ),
    ).toBeInTheDocument()
  })

  it('a failed transition shows the failure and retries the target with a PUT', async () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GPS],
          transition: transition({ target_source: 'gps', state: 'failed', failed_code: 'no_gps' }),
        }),
      }),
    )
    const block = metricBlock('distance')
    expect(within(block).getByText('The activity has no GPS data.')).toBeInTheDocument()
    fireEvent.click(within(block).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'gps' } })
  })

  it('a failed clear retries the removal; choosing an option never deletes', async () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GPS],
          transition: transition({ target_source: null, clear: true, state: 'failed', failed_code: 'parse_failed' }),
        }),
      }),
    )
    fireEvent.click(within(metricBlock('distance')).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      method: 'DELETE',
    })
  })

  it('a failed change to the matching recording retries the only group candidate with its sibling id', async () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GROUP],
          transition: transition({ target_source: 'group', state: 'failed', failed_code: 'source_unavailable' }),
        }),
      }),
    )
    expect(within(metricBlock('distance')).getByText('Distance could not be changed')).toBeInTheDocument()
    fireEvent.click(within(metricBlock('distance')).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'PUT',
      body: { source: 'group', source_activity_id: SIBLING_ID },
    })
  })

  it('a failed change to the group offers no retry when the sibling is ambiguous', () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GROUP, { ...GROUP, source_activity_id: 'act-0009', value: 17140 }],
          transition: transition({ target_source: 'group', state: 'failed', failed_code: 'source_unavailable' }),
        }),
      }),
    )
    expect(within(metricBlock('distance')).queryByRole('button', { name: 'Try again' })).toBeNull()
    // Dismissing stays possible: it removes only the failed change.
    expect(within(metricBlock('distance')).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument()
  })

  it('Dismiss removes only the failed change with its version', async () => {
    renderSection(
      check({
        distance: metric({
          version: 5,
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS, GROUP],
          decision: { source: 'gps', origin: 'user' },
          transition: transition({ target_source: 'group', state: 'failed', failed_code: 'source_unavailable' }),
        }),
      }),
    )
    fireEvent.click(within(metricBlock('distance')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'DELETE',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/transition`,
      headers: { 'If-Match': '5' },
    })
    expect(decisionCalls()[0].body).toBeUndefined()
  })

  it('Dismiss keeps an automatic or device rule decision instead of replacing it', async () => {
    renderSection(
      check({
        distance: metric({
          version: 3,
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS],
          decision: { source: 'gps', origin: 'device_rule', rule_device_id: DEVICE_ID },
          transition: transition({ target_source: 'file', state: 'failed', failed_code: 'parse_failed' }),
        }),
      }),
    )
    fireEvent.click(within(metricBlock('distance')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'DELETE',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/transition`,
    })
    expect(decisionCalls().some(c => c.method === 'PUT')).toBe(false)
  })

  it('Dismiss is offered where keeping the source would itself start a change', async () => {
    renderSection(
      check({
        // The imported distance is unknown: keeping it would re-read the original.
        distance: metric({
          file_value: null,
          file_origin: null,
          candidates: [GPS],
          transition: transition({ target_source: 'gps', state: 'failed', failed_code: 'no_gps' }),
        }),
        // The recorded altitude under an applied model would be restored in a job.
        elevation: elevation({
          version: 7,
          effective_source: 'recording',
          candidates: [RECORDING],
          dem_availability: { available: true, applied: true },
          transition: transition({ target_source: 'dem', state: 'failed', failed_code: 'coverage_partial' }),
        }),
      }),
    )
    expect(within(metricBlock('distance')).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument()
    fireEvent.click(within(metricBlock('elevation')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'DELETE',
      path: `/activities/${ACTIVITY_ID}/value-decisions/elevation/transition`,
      headers: { 'If-Match': '7' },
    })
  })

  it('a dismiss refused while the change still runs refreshes and says so', async () => {
    mocks.apiClient.mockImplementation((path: string, opts: { method?: string } = {}) =>
      path.endsWith('/transition')
        ? Promise.reject(new ApiError(409, 'Conflict', { code: 'value_transition_pending', status: 409 }))
        : route(path, opts),
    )
    renderSection(
      check({
        distance: metric({
          transition: transition({ target_source: 'gps', state: 'failed', failed_code: 'no_gps' }),
        }),
      }),
    )
    fireEvent.click(within(metricBlock('distance')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'info',
          title: 'The change is still running. The display has been refreshed.',
        }),
      ),
    )
  })

  it('locked options look disabled', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          dem_availability: { available: true, applied: false },
          transition: transition({ target_source: 'dem' }),
        }),
        distance: metric({ candidates: [GPS] }),
      }),
    )
    for (const radio of within(metricBlock('elevation')).getAllByRole('radio')) {
      expect(radio.closest('label')).toHaveClass('opacity-60')
    }
    for (const radio of within(metricBlock('distance')).getAllByRole('radio')) {
      expect(radio.closest('label')).not.toHaveClass('opacity-60')
    }
  })

  it('names each metric group once', () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }))
    const block = metricBlock('distance')
    expect(block).not.toHaveAttribute('role')
    expect(block).not.toHaveAttribute('aria-labelledby')
    expect(within(block).getByRole('group', { name: 'Distance' })).toBeInTheDocument()
  })
})

describe('DataCorrectionsSection decisions', () => {
  it('two metrics in flight: the first stays locked and keeps its device-rule offer', async () => {
    const pending: Record<string, (v: ValueCheck) => void> = {}
    mocks.apiClient.mockImplementation((path: string, opts: { method?: string; body?: unknown } = {}) => {
      if (path.includes('/value-decisions/')) {
        calls.push({ path, method: opts.method ?? 'GET', body: opts.body })
        const m = path.split('/').pop() as string
        return new Promise(r => {
          pending[m] = r
        })
      }
      return route(path, opts)
    })
    renderSection(
      check({
        distance: metric({ candidates: [GPS] }),
        elevation: elevation({ candidates: [RECORDING] }),
      }),
    )
    choose('distance', /GPS recording/)
    choose('elevation', /Recorded altitude/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(2))

    // Both locked while both are in flight.
    for (const m of ['distance', 'elevation']) {
      await waitFor(() => expect(within(metricBlock(m)).getByRole('group')).toHaveAttribute('aria-busy', 'true'))
      for (const radio of within(metricBlock(m)).getAllByRole('radio')) {
        expect(radio).toHaveAttribute('aria-disabled', 'true')
      }
    }
    // The first one cannot be sent again with its old version.
    const distanceApply = within(metricBlock('distance')).getByRole('button', { name: 'Apply' })
    expect(distanceApply).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(distanceApply)
    expect(decisionCalls()).toHaveLength(2)

    // The first request ends: its offer shows, the second stays locked.
    pending.distance(check({ distance: metric({ candidates: [GPS], effective_source: 'gps', version: 4 }) }))
    expect(
      await within(metricBlock('distance')).findByText(/Apply this correction to all future activities/),
    ).toBeInTheDocument()
    expect(within(metricBlock('elevation')).getByRole('group')).toHaveAttribute('aria-busy', 'true')

    // The second ends: both offers are there, each in its group.
    pending.elevation(check({ elevation: elevation({ candidates: [RECORDING], effective_source: 'recording' }) }))
    expect(
      await within(metricBlock('elevation')).findByText(/Apply this correction to all future activities/),
    ).toBeInTheDocument()
    expect(
      within(metricBlock('distance')).getByText(/Apply this correction to all future activities/),
    ).toBeInTheDocument()
  })

  it('selecting a group candidate PUTs it with the sibling id', async () => {
    renderSection(check({ distance: metric({ candidates: [GPS, GROUP] }) }), activity(), group())
    choose('distance', /Value of the matching recording/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'PUT',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      body: { source: 'group', source_activity_id: SIBLING_ID },
    })
  })

  it('offers to go back to automatic after an own choice and removes the decision with one DELETE', async () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'file',
          candidates: [GPS],
          decision: { source: 'file', origin: 'user' },
          review_state: 'acknowledged',
        }),
      }),
    )
    const block = metricBlock('distance')
    expect(within(block).getByText('You chose this source yourself.')).toBeInTheDocument()
    fireEvent.click(within(block).getByRole('button', { name: 'Choose automatically' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'DELETE',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      headers: { 'If-Match': '3' },
    })
  })

  it('offers no way back to automatic without an own choice, while an option is marked, or during a change', () => {
    const own = { source: 'gps' as const, origin: 'user' as const }
    const { unmount } = renderSection(
      check({
        distance: metric({ candidates: [GPS], decision: { source: 'gps', origin: 'auto' }, effective_source: 'gps' }),
        moving_time: metric({ candidates: [GPS], review_state: null }),
      }),
    )
    expect(screen.queryByRole('button', { name: 'Choose automatically' })).toBeNull()
    unmount()

    renderSection(check({ distance: metric({ candidates: [GPS, GROUP], effective_source: 'gps', decision: own }) }))
    const block = metricBlock('distance')
    expect(within(block).getByRole('button', { name: 'Choose automatically' })).toBeInTheDocument()
    fireEvent.click(within(block).getByRole('radio', { name: /Imported value/ }))
    expect(within(block).queryByRole('button', { name: 'Choose automatically' })).toBeNull()
  })

  it('does not send the removal while a change of the metric runs', () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GPS],
          decision: { source: 'gps', origin: 'user' },
          transition: transition({ target_source: 'gps' }),
        }),
      }),
    )
    const button = within(metricBlock('distance')).getByRole('button', { name: 'Choose automatically' })
    expect(button).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(button)
    expect(decisionCalls()).toHaveLength(0)
  })

  it('tells a confirmed automatic correction from an own choice', () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS],
          decision: { source: 'gps', origin: 'auto' },
          review_state: 'acknowledged',
        }),
        moving_time: metric({
          effective_source: 'gps',
          candidates: [GPS],
          decision: { source: 'gps', origin: 'user' },
          review_state: 'acknowledged',
        }),
        elevation: elevation({
          effective_source: 'recording',
          candidates: [RECORDING],
          decision: { source: 'recording', origin: 'device_rule', rule_device_id: DEVICE_ID },
          review_state: 'acknowledged',
        }),
      }),
    )
    expect(within(metricBlock('distance')).getByText('Corrected automatically · confirmed')).toBeInTheDocument()
    expect(within(metricBlock('elevation')).getByText('Corrected by device rule · confirmed')).toBeInTheDocument()
    const own = metricBlock('moving_time')
    expect(within(own).queryByText(/confirmed/)).toBeNull()
    expect(within(own).getByText('You chose this source yourself.')).toBeInTheDocument()
    // An automatic correction has no own-choice action; the source selection changes it.
    expect(within(metricBlock('distance')).queryByRole('button', { name: 'Choose automatically' })).toBeNull()
  })

  it('does not call an open automatic correction confirmed', () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS],
          decision: { source: 'gps', origin: 'auto' },
          review_state: 'open',
          verdict: 'impossible',
          reason_code: 'distance_impossible',
        }),
      }),
    )
    expect(screen.queryByText(/confirmed/)).toBeNull()
  })

  it('choosing the imported value is a PUT, never a DELETE', async () => {
    renderSection(
      check({
        distance: metric({
          effective_source: 'gps',
          effective_value: 17240,
          candidates: [GPS],
          decision: { source: 'gps', origin: 'auto' },
        }),
      }),
    )
    choose('distance', /Imported value/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'file' } })
    expect(calls.some(c => c.method === 'DELETE')).toBe(false)
  })

  it('offers a strict device rule under the group after choosing GPS', async () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }))
    choose('distance', /GPS recording/)
    expect(
      await within(metricBlock('distance')).findByText(/Apply this correction to all future activities/),
    ).toBeInTheDocument()
  })

  it('offers nothing after choosing a group candidate', async () => {
    renderSection(check({ distance: metric({ candidates: [GROUP] }) }))
    choose('distance', /Value of the matching recording/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await settled()
    expect(screen.queryByText(/all future activities/)).not.toBeInTheDocument()
  })

  it('offers nothing without a recording device', async () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }), activity({ recording_device_id: null }))
    choose('distance', /GPS recording/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await settled()
    expect(screen.queryByText(/all future activities/)).not.toBeInTheDocument()
  })

  it('changing the radio only marks the option: arrow keys save nothing, cancel restores', () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }))
    const block = metricBlock('distance')
    const imported = within(block).getByRole('radio', { name: /Imported value/ })
    const gps = within(block).getByRole('radio', { name: /GPS recording/ })
    // A keyboard arrow on a native radio group fires the change of the next radio.
    fireEvent.click(gps)
    expect(gps).toBeChecked()
    expect(decisionCalls()).toHaveLength(0)
    fireEvent.click(within(block).getByRole('button', { name: 'Cancel' }))
    expect(imported).toBeChecked()
    expect(within(block).queryByRole('button', { name: 'Apply' })).toBeNull()
    // Marking the effective option again also clears the mark.
    fireEvent.click(gps)
    fireEvent.click(imported)
    expect(within(block).queryByRole('button', { name: 'Apply' })).toBeNull()
    expect(decisionCalls()).toHaveLength(0)
  })

  it('keeps the focus in the group while the change is saved and afterwards', async () => {
    let resolve: (v: ValueCheck) => void = () => {}
    mocks.apiClient.mockImplementation((path: string, opts: { method?: string } = {}) =>
      path.includes('/value-decisions/') ? new Promise(r => (resolve = r)) : route(path, opts),
    )
    renderSection(check({ distance: metric({ candidates: [GPS] }) }), activity({ recording_device_id: null }))
    const block = metricBlock('distance')
    fireEvent.click(within(block).getByRole('radio', { name: /GPS recording/ }))
    const apply = within(block).getByRole('button', { name: 'Apply' })
    apply.focus()
    fireEvent.click(apply)
    await waitFor(() => expect(within(block).getByRole('group')).toHaveAttribute('aria-busy', 'true'))
    expect(apply).toHaveAttribute('aria-disabled', 'true')
    expect(document.activeElement).toBe(apply)
    resolve(
      check({
        distance: metric({ candidates: [GPS], effective_source: 'gps', decision: { source: 'gps', origin: 'user' } }),
      }),
    )
    await waitFor(() => expect(within(block).queryByRole('button', { name: 'Apply' })).toBeNull())
    expect(document.activeElement).toBe(within(block).getByRole('radio', { name: /GPS recording/ }))
  })
})

// ── What the value check found, per metric group ───────────────────────────

function distanceAuto(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return metric({
    effective_source: 'gps',
    effective_value: 17240,
    candidates: [GPS],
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
    candidates: [GPS],
    suggested: { source: 'gps' },
    verdict: 'notable',
    reason_code: 'dist_differs',
    reason_params: { file_value: 12130, candidate_value: 17240 },
    review_state: 'open',
    ...overrides,
  })
}

const stateLine = (m: string) => metricBlock(m).querySelector('[data-kind]') as HTMLElement | null

describe('DataCorrectionsSection review state', () => {
  it('shows an automatic correction with reason and its actions at the top of the group', () => {
    renderSection(check({ distance: distanceAuto() }))
    const line = stateLine('distance') as HTMLElement
    expect(line).toHaveAttribute('data-kind', 'correction')
    expect(within(line).getByText(/Distance corrected automatically: 12\.1 km → 17\.2 km/)).toBeInTheDocument()
    expect(within(line).getByText(/over 884 recorded points while the position changed by 4\.5 km/)).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Confirm' })).toHaveClass('bg-accent-DEFAULT')
    expect(within(line).getByRole('button', { name: 'Undo' })).not.toHaveClass('bg-accent-DEFAULT')
    // The option list is the candidate table: no separate details.
    expect(screen.queryByRole('button', { name: /Details/ })).toBeNull()
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('titles a device-rule correction and shows the descent as a second line', () => {
    renderSection(
      check({
        elevation: elevation({
          effective_source: 'recording',
          effective_value: 745,
          effective_loss_value: 855,
          candidates: [RECORDING],
          verdict: 'notable',
          reason_code: 'elev_gain_differs',
          reason_params: { file_value: 120, candidate_value: 745 },
          decision: { source: 'recording', origin: 'device_rule', rule_device_id: DEVICE_ID },
          review_state: 'open',
        }),
      }),
    )
    const line = stateLine('elevation') as HTMLElement
    expect(within(line).getByText(/Elevation.* corrected by a device rule: 120 m → 745 m/)).toBeInTheDocument()
    expect(within(line).getByText('Descent: 250 m → 855 m')).toBeInTheDocument()
  })

  it('Confirm acknowledges with the metric version as If-Match', async () => {
    renderSection(check({ distance: distanceAuto({ version: 7 }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/acknowledge`,
      method: 'POST',
      headers: { 'If-Match': '7' },
    })
  })

  it('Undo takes back the automatic correction with one request', async () => {
    decisionResult = check({
      distance: distanceAuto({ decision: null, effective_source: 'file', review_state: 'open' }),
    })
    renderSection(check({ distance: distanceAuto() }), activity({ recording_device_id: null }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'POST',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/revert`,
    })
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'The hint stays open; you can apply or ignore the suggestion later.',
      }),
    )
  })

  it('Undo says nothing about an open hint when the returned finding is not open', async () => {
    decisionResult = check({
      distance: distanceAuto({ decision: null, effective_source: 'file', review_state: 'acknowledged' }),
    })
    renderSection(check({ distance: distanceAuto() }), activity({ recording_device_id: null }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await settled()
    expect(mocks.addToast).not.toHaveBeenCalledWith(
      expect.objectContaining({ title: 'The hint stays open; you can apply or ignore the suggestion later.' }),
    )
  })

  it('shows the unknown imported value', () => {
    renderSection(check({ distance: distanceAuto({ file_value: null, file_origin: null }) }))
    expect(
      within(stateLine('distance') as HTMLElement).getByText(
        /Imported value unknown \(corrected before the value check\) → 17\.2 km/,
      ),
    ).toBeInTheDocument()
  })

  it('renders a hint with an impossible verdict: Apply selects and applies the suggestion in one step', async () => {
    let resolve: (v: ValueCheck) => void = () => {}
    mocks.apiClient.mockImplementation((path: string, opts: { method?: string; body?: unknown } = {}) => {
      if (path.includes('/value-decisions/')) {
        calls.push({ path, method: opts.method ?? 'GET', body: opts.body })
        return new Promise(r => (resolve = r))
      }
      return route(path, opts)
    })
    renderSection(
      check({
        distance: distanceHint({
          verdict: 'impossible',
          reason_code: 'dist_lower_bound',
          reason_params: { file_value: 12130, lower_bound_m: 13000 },
        }),
      }),
      activity({ recording_device_id: null }),
    )
    const line = stateLine('distance') as HTMLElement
    expect(within(line).getByText(/Distance looks implausible: 12\.1 km, suggested 17\.2 km/)).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
    fireEvent.click(within(line).getByRole('button', { name: 'Apply' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'gps' } })
    // The spinner sits on the suggested option while the change is saved.
    const gpsRow = within(metricBlock('distance'))
      .getByRole('radio', { name: /GPS recording/ })
      .closest('label')
    expect(within(gpsRow as HTMLElement).getByLabelText('Distance is being changed …')).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Apply' })).toHaveAttribute('aria-disabled', 'true')
    resolve(check())
    await waitFor(() =>
      expect(within(line).getByRole('button', { name: 'Apply' })).not.toHaveAttribute('aria-disabled'),
    )
  })

  it('hides Apply when nothing is suggested', () => {
    renderSection(check({ distance: distanceHint({ suggested: null }) }))
    expect(screen.getByText('Distance looks implausible: 12.1 km')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
  })

  it('shows a hint without any candidate, so it can still be ignored', () => {
    renderSection(check({ distance: distanceHint({ candidates: [], suggested: null }) }))
    expect(within(metricBlock('distance')).getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
    expect(within(metricBlock('distance')).getAllByRole('radio')).toHaveLength(1)
  })

  it('Ignore issues exactly one PUT of the imported value', async () => {
    renderSection(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      method: 'PUT',
      body: { source: 'file' },
    })
    await settled()
    expect(decisionCalls()).toHaveLength(1)
    expect(calls.some(c => c.path.endsWith('/acknowledge'))).toBe(false)
  })

  it('keeps one filled button per group: marking an option hides the state actions', () => {
    renderSection(check({ distance: distanceHint(), moving_time: distanceAuto() }))
    for (const m of ['distance', 'moving_time']) {
      expect(metricBlock(m).querySelectorAll('button.bg-accent-DEFAULT')).toHaveLength(1)
    }
    const block = metricBlock('distance')
    fireEvent.click(within(block).getByRole('radio', { name: /GPS recording/ }))
    expect(within(block).queryByRole('button', { name: 'Ignore' })).toBeNull()
    expect(block.querySelectorAll('button.bg-accent-DEFAULT')).toHaveLength(1)
    fireEvent.click(within(block).getByRole('button', { name: 'Cancel' }))
    expect(within(block).getByRole('button', { name: 'Ignore' })).toBeInTheDocument()
  })

  it('shows a pending transition as one spinner line without actions', () => {
    renderSection(
      check({ moving_time: metric({ candidates: [], transition: transition({ target_source: 'recording' }) }) }),
    )
    const block = metricBlock('moving_time')
    expect(within(block).getByText('Moving time is being changed …')).toBeInTheDocument()
    expect(within(block).queryAllByRole('button')).toHaveLength(0)
  })

  it('a pending split replaces the elevation actions with one line', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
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
    const block = metricBlock('elevation')
    expect(within(block).getByText('Activity is being split …')).toBeInTheDocument()
    expect(within(block).getByText('The elevation changes once the split has finished.')).toBeInTheDocument()
    expect(within(block).queryByText(/chosen source not available/)).toBeNull()
    expect(within(block).queryAllByRole('button')).toHaveLength(0)
  })

  it('a split that failed before splitting can be dismissed', async () => {
    renderSection(
      check({
        elevation: elevation({
          version: 6,
          transition: transition({
            state: 'failed',
            failed_code: 'parse_failed',
            split: { split_at: '2026-01-02T10:00:00Z', new_activity_id: SIBLING_ID, done: false },
          }),
        }),
      }),
    )
    fireEvent.click(within(metricBlock('elevation')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      method: 'DELETE',
      path: `/activities/${ACTIVITY_ID}/value-decisions/elevation/transition`,
      headers: { 'If-Match': '6' },
    })
  })

  it('a split that failed before splitting links to the editor and offers no retry', () => {
    renderSection(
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
    const block = metricBlock('elevation')
    expect(within(block).getByText('Split failed, the activity is unchanged')).toBeInTheDocument()
    expect(within(block).getByRole('link', { name: 'Open in editor' })).toHaveAttribute(
      'href',
      `/activities/${ACTIVITY_ID}/edit`,
    )
    expect(within(block).queryByRole('button', { name: 'Try again' })).toBeNull()
  })

  it('a split that failed after splitting re-applies the elevation model and links part 2', async () => {
    renderSection(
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
    const block = metricBlock('elevation')
    expect(within(block).getByText(/Split done, but the elevation model/)).toBeInTheDocument()
    expect(within(block).getByText(/does not cover the whole route/)).toBeInTheDocument()
    expect(within(block).getByRole('link', { name: 'Open part 2' })).toHaveAttribute(
      'href',
      `/activities/${SIBLING_ID}`,
    )
    fireEvent.click(within(block).getByRole('button', { name: 'Apply elevation model again' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/elevation`,
      method: 'PUT',
      body: { source: 'dem' },
      headers: { 'If-Match': '4' },
    })
    expect(within(block).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument()
  })

  it('a failed elevation change retries its target as a link', async () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
          dem_availability: { available: true, applied: false },
          transition: transition({ state: 'failed', failed_code: 'coverage_partial' }),
        }),
      }),
    )
    const block = metricBlock('elevation')
    expect(within(block).getByText('Elevation could not be changed', { exact: false })).toBeInTheDocument()
    const retry = within(block).getByRole('button', { name: 'Try again' })
    expect(retry).not.toHaveClass('bg-accent-DEFAULT')
    fireEvent.click(retry)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'dem' } })
  })

  it('a DEM fallback offers Confirm and, when available, re-applying the model', () => {
    renderSection(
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
    const line = stateLine('elevation') as HTMLElement
    expect(within(line).getByText(/chosen source not available, imported value applies/)).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Confirm' })).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Apply elevation model again' })).toBeInTheDocument()
  })

  it('a fallback without DEM availability offers no re-apply', () => {
    renderSection(
      check({
        elevation: elevation({
          candidates: [RECORDING],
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

  it('notes the lift section once, in the state line', () => {
    renderSection(check({ distance: distanceAuto() }), activity({ lift_distance_m: 2500 }))
    const notes = within(metricBlock('distance')).getAllByText(
      'Values include the lift section; the figures above subtract 2.5 km.',
    )
    expect(notes).toHaveLength(1)
    expect(stateLine('distance')).toContainElement(notes[0])
  })

  it('omits the lift note when lift subtraction is off', () => {
    renderSection(
      check({ distance: distanceAuto() }),
      activity({ lift_distance_m: 2500, exclude_lift_subtraction: true }),
    )
    expect(screen.queryByText(/lift section/)).not.toBeInTheDocument()
  })

  it('shows the recompute line even without a metric group', () => {
    renderSection(check({ recompute_pending: true }))
    expect(screen.getByText("The activity's values are being updated …")).toBeInTheDocument()
    expect(document.querySelector('[data-metric]')).toBeNull()
  })

  it('names the group member, the file origin, the method and the quality reasons in the options', () => {
    renderSection(
      check({
        distance: distanceAuto({
          candidates: [GPS, { ...GROUP, quality: { tier: 'fair', reasons: ['gps_coverage_low', 'large_gaps'] } }],
        }),
        moving_time: metric({
          effective_value: 9973,
          file_value: 9973,
          file_origin: 'stream_min',
          candidates: [{ source: 'recording', value: 17908, method: 'displacement', quality: { tier: 'good' } }],
        }),
      }),
      activity(),
      group(),
    )
    const block = metricBlock('distance')
    expect(within(block).getByText('Reported by the recording device')).toBeInTheDocument()
    expect(within(block).getByText('Bike computer B')).toBeInTheDocument()
    expect(
      within(block).getByText(
        `${i18n.t('valueCheck.qualityReason.gps_coverage_low')} · ${i18n.t('valueCheck.qualityReason.large_gaps')}`,
      ),
    ).toBeInTheDocument()
    expect(within(block).getByRole('radio', { name: /GPS recording/ })).toBeChecked()
    expect(
      within(metricBlock('moving_time')).getByText(i18n.t('valueCheck.movingMethod.displacement')),
    ).toBeInTheDocument()
  })

  it('each group is a focus target with a stable id for opening the dialog at a metric', () => {
    renderSection(check({ distance: distanceAuto() }))
    const block = metricBlock('distance')
    expect(block).toHaveAttribute('id', 'value-check-group-distance')
    expect(block).toHaveAttribute('tabindex', '-1')
    expect(within(block).getByRole('heading', { level: 3, name: 'Distance' })).toBeInTheDocument()
  })
})

describe('DataCorrectionsSection preliminary finding', () => {
  const prelim = (overrides: Partial<ValueMetricState> = {}) =>
    distanceHint({
      suggested: null,
      verdict: null,
      reason_code: null,
      review_state: null,
      preliminary: {
        verdict: 'impossible',
        reason_code: 'dist_lower_bound',
        reason_params: { file_value: 12130, lower_bound_m: 13000 },
        suggested: { source: 'gps' },
      },
      ...overrides,
    })

  it('shows what looks implausible, that it is not checked yet, and offers the suggestion', () => {
    renderSection(check({ distance: prelim() }), activity({ recording_device_id: null }))
    const line = stateLine('distance') as HTMLElement
    expect(line).toHaveAttribute('data-kind', 'preliminary')
    expect(
      within(line).getByText('Distance: not checked yet, 12.1 km looks implausible, suggested 17.2 km'),
    ).toBeInTheDocument()
    expect(within(line).getByText(/is shorter than the straight line along the recording/)).toBeInTheDocument()
    expect(within(line).getByText(i18n.t('valueCheck.notice.preliminaryNote'))).toBeInTheDocument()
    expect(within(line).getByRole('button', { name: 'Apply suggestion' })).toHaveClass('bg-accent-DEFAULT')
    // Nothing is stored for it, so there is nothing to ignore or confirm.
    expect(within(line).queryByRole('button', { name: 'Ignore' })).toBeNull()
    expect(within(line).queryByRole('button', { name: 'Confirm' })).toBeNull()
  })

  it('Apply suggestion stores the suggested source with the metric version as If-Match', async () => {
    renderSection(check({ distance: prelim({ version: 5 }) }), activity({ recording_device_id: null }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply suggestion' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance`,
      method: 'PUT',
      body: { source: 'gps' },
      headers: { 'If-Match': '5' },
    })
  })

  it('names the finding without a suggestion and offers no apply button', () => {
    renderSection(
      check({
        distance: prelim({
          candidates: [],
          preliminary: { verdict: 'notable', reason_code: 'dist_differs', suggested: null },
        }),
      }),
    )
    const line = stateLine('distance') as HTMLElement
    expect(within(line).getByText('Distance: not checked yet, 12.1 km looks implausible')).toBeInTheDocument()
    expect(within(line).queryByRole('button')).toBeNull()
  })

  it('is ignored when the activity has a stored assessment', () => {
    renderSection(check({ distance: prelim({ review_state: 'acknowledged' }) }))
    expect(stateLine('distance')).toBeNull()
  })
})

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

  it('offers strict inside the group after applying the GPS suggestion', async () => {
    renderSection(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    expect(
      await within(metricBlock('distance')).findByText(/Apply this correction to all future activities/),
    ).toBeInTheDocument()
  })

  it('offers nothing after applying a group suggestion', async () => {
    renderSection(
      check({
        distance: distanceHint({
          candidates: [{ source: 'group', source_activity_id: SIBLING_ID, value: 17130, quality: { tier: 'good' } }],
          suggested: { source: 'group', source_activity_id: SIBLING_ID },
          reason_code: 'dist_group_evidence',
          reason_params: { file_value: 12130, sibling_value: 17130 },
        }),
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0].body).toEqual({ source: 'group', source_activity_id: SIBLING_ID })
    await settled()
    expect(screen.queryByText(/all future activities/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('offers trust after ignoring a notable hint', async () => {
    renderSection(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
  })

  it('offers nothing after ignoring an impossible hint', async () => {
    renderSection(check({ distance: distanceHint({ verdict: 'impossible_unverified' }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Ignore' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await settled()
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('offers trust after undoing an automatic correction', async () => {
    renderSection(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    // Taking back keeps the finding open: no decision of the user.
    expect(decisionCalls()[0]).toMatchObject({
      method: 'POST',
      path: `/activities/${ACTIVITY_ID}/value-decisions/distance/revert`,
    })
  })

  it('undoing a device-rule correction keeps the imported value as the user decision', async () => {
    renderSection(check({ distance: distanceAuto({ decision: { source: 'gps', origin: 'device_rule' } }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    expect(decisionCalls()[0]).toMatchObject({ method: 'PUT', body: { source: 'file' } })
  })

  it('offers nothing when the device already has that rule for the metric', async () => {
    rules = [{ metric: 'distance', policy: 'trust' }]
    renderSection(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.some(c => c.path === `/hardware/${DEVICE_ID}/value-rules`)).toBe(true))
    await settled()
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
  })

  it('says that accepting replaces the device rule of another policy for the metric', async () => {
    rules = [{ metric: 'distance', policy: 'strict' }]
    renderSection(check({ distance: distanceAuto({ decision: { source: 'gps', origin: 'device_rule' } }) }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    expect(screen.getByText("This replaces the device's current rule for this value (Strict).")).toBeInTheDocument()
  })

  it('mentions no replacement when the device has no rule for the metric', async () => {
    rules = [{ metric: 'elevation', policy: 'strict' }]
    renderSection(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    expect(await screen.findByText(/Trust the imported values of this device/)).toBeInTheDocument()
    expect(screen.queryByText(/replaces the device's current rule/)).not.toBeInTheDocument()
  })

  it('dismiss hides the offer for this metric and keeps the focus on its choice', async () => {
    renderSection(check({ distance: distanceAuto() }))
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    const no = await screen.findByRole('button', { name: 'No, thanks' })
    no.focus()
    fireEvent.click(no)
    expect(screen.queryByText(/Trust the imported values/)).not.toBeInTheDocument()
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(metricBlock('distance'))
          .getAllByRole('radio')
          .find(r => (r as HTMLInputElement).checked),
      ),
    )
  })

  it('closing the apply dialog puts the focus back on the metric choice', async () => {
    jobCounts = { auto: 0, device_rule: 3, hints: 0, new_hints: 0, removals: 0 }
    renderSection(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText('3 of them by device rule')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(metricBlock('distance'))
          .getAllByRole('radio')
          .find(r => (r as HTMLInputElement).checked),
      ),
    )
  })

  it('accepting creates the rule and shows the dry-run counts in a dialog, then applies', async () => {
    jobCounts = { auto: 0, device_rule: 3, hints: 2, new_hints: 0, removals: 1 }
    renderSection(check({ distance: distanceHint() }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))

    const dialog = await screen.findByRole('dialog')
    expect(
      await within(dialog).findByText('Distance, elevation or moving time changes for 5 activities in total'),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('3 of them by device rule')).toBeInTheDocument()
    expect(within(dialog).getByText('Afterwards 2 activities show a hint')).toBeInTheDocument()
    expect(within(dialog).getByText('1 activity is reset to the imported value')).toBeInTheDocument()
    expect(within(dialog).queryByText(/corrected automatically/)).not.toBeInTheDocument()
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
