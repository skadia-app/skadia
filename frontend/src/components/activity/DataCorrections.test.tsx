import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueTransition } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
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

function route(path: string, opts: { method?: string; body?: unknown; headers?: Record<string, string> } = {}) {
  const method = opts.method ?? 'GET'
  calls.push({ path, method, body: opts.body, headers: opts.headers })
  if (path === `/hardware/${DEVICE_ID}/value-rules` && method === 'GET') return Promise.resolve({ rules })
  if (path.includes('/value-decisions/')) return Promise.resolve(decisionResult)
  if (path.includes('/value-check')) return Promise.resolve({ value_check: check() })
  return Promise.reject(new Error(`unexpected request ${method} ${path}`))
}

function renderSection(
  vc: ValueCheck | null | undefined,
  act: Activity = activity(),
  recordingGroup: RecordingGroup | null = null,
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <DataCorrectionsSection activity={act} valueCheck={vc} recordingGroup={recordingGroup} />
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

  it('renders nothing when no metric has an option besides the imported value', () => {
    expect(renderSection(check()).container).toBeEmptyDOMElement()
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

  it('a failed clear offers no retry: the selector never deletes a decision', () => {
    renderSection(
      check({
        distance: metric({
          candidates: [GPS],
          transition: transition({ target_source: null, clear: true, state: 'failed', failed_code: 'parse_failed' }),
        }),
      }),
    )
    expect(within(metricBlock('distance')).queryByRole('button', { name: 'Try again' })).toBeNull()
  })
})

describe('DataCorrectionsSection decisions', () => {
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
    await new Promise(r => setTimeout(r, 20))
    expect(screen.queryByText(/all future activities/)).not.toBeInTheDocument()
  })

  it('offers nothing without a recording device', async () => {
    renderSection(check({ distance: metric({ candidates: [GPS] }) }), activity({ recording_device_id: null }))
    choose('distance', /GPS recording/)
    await waitFor(() => expect(decisionCalls()).toHaveLength(1))
    await new Promise(r => setTimeout(r, 20))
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
