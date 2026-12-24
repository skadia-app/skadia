import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Activity, StreamPoint } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueTransition, ValueTransitionSplit } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { TrimSplitControls } from './TrimSplitControls'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  fetchActivity: vi.fn(),
  addToast: vi.fn(),
  navigate: vi.fn(),
  splitIndexChange: vi.fn(),
  capabilities: { dem_correction: true } as Record<string, unknown>,
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))

vi.mock('@/api/activities', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activities')>()),
  fetchActivity: mocks.fetchActivity,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))

vi.mock('react-router-dom', async importOriginal => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useNavigate: () => mocks.navigate,
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

// ── Synthetic fixtures ────────────────────────────────────────────────────────

const ACTIVITY_ID = 'act-0001'
const PART2_ID = 'act-0002'
const START_MS = Date.parse('2026-01-02T08:00:00Z')
const POINTS = 200
const SPLIT_INDEX = 100
// The point the component sends: point 100, 10 s per point.
const SENT_SPLIT_AT = new Date(START_MS + SPLIT_INDEX * 10_000).toISOString()
// The server echoes it in UTC RFC3339 without sub-seconds.
const SERVER_SPLIT_AT = '2026-01-02T08:16:40Z'
const SPLIT_PATH = `/activities/${ACTIVITY_ID}/split`

const streams: StreamPoint[] = Array.from({ length: POINTS }, (_, i) => ({
  time: new Date(START_MS + i * 10_000).toISOString(),
  lat: 10 + i * 0.0001,
  lng: 20,
})) as StreamPoint[]

const activity = {
  id: ACTIVITY_ID,
  title: 'Synthetic hike',
  sport_type: 'hiking',
  started_at: '2026-01-02T08:00:00Z',
  elapsed_time_s: (POINTS - 1) * 10,
  recording_group_id: null,
  parent_id: null,
} as unknown as Activity

function metric(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 745,
    file_value: 745,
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

function check(elevation: Partial<ValueMetricState> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric({ effective_value: 17240, file_value: 17240 }),
    elevation: metric(elevation),
    moving_time: metric({ effective_value: 9973, file_value: 9973 }),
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

function splitCheck(state: 'pending' | 'failed', done: boolean, failedCode: string | null = null): ValueCheck {
  const split: ValueTransitionSplit = { split_at: SERVER_SPLIT_AT, new_activity_id: PART2_ID, done }
  return check({
    effective_source: 'dem',
    split_pending: state === 'pending',
    transition: transition({ state, failed_code: failedCode, split }),
  })
}

const DEM_APPLIED = check({ effective_source: 'dem' })

function problem(status: number, code: string, extra: Record<string, unknown> = {}): ApiError {
  const json = { status, code, title: 'Problem', ...extra }
  return new ApiError(status, JSON.stringify(json), json)
}

const accepted = {
  job_id: 'job-0001',
  status: 'started',
  activity_id: ACTIVITY_ID,
  new_activity_id: PART2_ID,
  split_at: SERVER_SPLIT_AT,
}

let qc: QueryClient
let invalidated: unknown[][]

function Wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function controls(valueCheck: ValueCheck | null | undefined) {
  return (
    <TrimSplitControls
      activity={activity}
      streams={streams}
      totalPoints={POINTS}
      trimStart={0}
      trimEnd={POINTS - 1}
      onTrimStartChange={vi.fn()}
      onTrimEndChange={vi.fn()}
      splitIndex={SPLIT_INDEX}
      onSplitIndexChange={mocks.splitIndexChange}
      onSetFromMap={vi.fn()}
      activeMapSelect={null}
      initialMode="split"
      valueCheck={valueCheck}
    />
  )
}

function renderControls(valueCheck: ValueCheck | null | undefined = DEM_APPLIED) {
  const view = render(controls(valueCheck), { wrapper: Wrapper })
  return { ...view, update: (vc: ValueCheck | null | undefined) => view.rerender(controls(vc)) }
}

/** Opens the confirm area and confirms the plain split. */
async function confirmSplit() {
  const buttons = screen.getAllByRole('button', { name: 'Split' })
  fireEvent.click(buttons[buttons.length - 1])
  fireEvent.click(screen.getByRole('button', { name: 'Split now' }))
  await waitFor(() => expect(mocks.apiClient).toHaveBeenCalled())
}

function splitBodies(): unknown[] {
  return mocks.apiClient.mock.calls.filter(c => c[0] === SPLIT_PATH).map(c => (c[1] as { body: unknown }).body)
}

/** Refused plain split → one-step retry → 202. */
async function startOneStep(view: ReturnType<typeof renderControls>) {
  mocks.apiClient
    .mockRejectedValueOnce(
      problem(422, 'split_requires_recorded_altitude', { reapply_elevation_model: { available: true } }),
    )
    .mockResolvedValueOnce(accepted)
  await confirmSplit()
  fireEvent.click(await screen.findByRole('button', { name: 'Split and apply elevation model again' }))
  await screen.findByText('Activity is being split …')
  return view
}

function invalidatedKey(key: unknown[]): boolean {
  return invalidated.some(k => JSON.stringify(k) === JSON.stringify(key))
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  mocks.apiClient.mockReset()
  mocks.fetchActivity.mockReset()
  mocks.addToast.mockReset()
  mocks.navigate.mockReset()
  mocks.splitIndexChange.mockReset()
  mocks.capabilities = { dem_correction: true }
  qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  invalidated = []
  const original = qc.invalidateQueries.bind(qc)
  qc.invalidateQueries = ((filters?: { queryKey?: unknown[] }) => {
    if (filters?.queryKey) invalidated.push(filters.queryKey)
    return original(filters)
  }) as typeof qc.invalidateQueries
})

describe('TrimSplitControls split', () => {
  it('plain 201 split navigates to part 2 as before', async () => {
    mocks.apiClient.mockResolvedValueOnce({ activity_id: ACTIVITY_ID, new_activity_id: PART2_ID })
    renderControls(check())
    await confirmSplit()
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith(`/activities/${PART2_ID}`))
    expect(splitBodies()).toEqual([{ split_at: SENT_SPLIT_AT }])
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', title: 'Activity split' }))
    expect(invalidatedKey(['activity', ACTIVITY_ID])).toBe(true)
  })

  it('422 with the one-step split available offers the button; the retry carries the flag and the same split_at', async () => {
    const view = renderControls()
    await startOneStep(view)
    expect(screen.queryByRole('button', { name: 'Split now' })).not.toBeInTheDocument()
    const bodies = splitBodies()
    expect(bodies).toEqual([{ split_at: SENT_SPLIT_AT }, { split_at: SENT_SPLIT_AT, reapply_elevation_model: true }])
    // The refusal shows no toast.
    expect(mocks.addToast).not.toHaveBeenCalled()
    // Running state: the split controls are locked.
    expect(screen.getByRole('slider')).toBeDisabled()
    expect(screen.getByRole('textbox', { name: /split/i })).toBeDisabled()
  })

  it('shows the recorded-altitude notice and the plain label', async () => {
    mocks.apiClient.mockRejectedValueOnce(
      problem(422, 'split_requires_recorded_altitude', { reapply_elevation_model: { available: true } }),
    )
    renderControls()
    await confirmSplit()
    expect(await screen.findByText(/comes from the elevation model/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Split and apply elevation model again' })).toBeEnabled()
  })

  it('uses the pending text while the elevation model is being applied', async () => {
    mocks.apiClient.mockRejectedValueOnce(
      problem(422, 'split_requires_recorded_altitude', { reapply_elevation_model: { available: true } }),
    )
    renderControls(check({ transition: transition({ target_source: 'dem', state: 'pending' }) }))
    await confirmSplit()
    expect(await screen.findByText(/currently being applied/)).toBeInTheDocument()
    expect(screen.queryByText(/comes from the elevation model/)).not.toBeInTheDocument()
  })

  it('labels the button differently without the elevation model capability', async () => {
    mocks.capabilities = { dem_correction: false }
    mocks.apiClient.mockRejectedValueOnce(
      problem(422, 'split_requires_recorded_altitude', { reapply_elevation_model: { available: true } }),
    )
    renderControls()
    await confirmSplit()
    expect(
      await screen.findByRole('button', { name: 'Split (elevation model not available afterwards)' }),
    ).toBeInTheDocument()
  })

  it('without an original file shows the reason and no button', async () => {
    mocks.apiClient.mockRejectedValueOnce(
      problem(422, 'split_requires_recorded_altitude', {
        reapply_elevation_model: { available: false, reason: 'no_original_file' },
      }),
    )
    renderControls()
    await confirmSplit()
    expect(await screen.findByText('Splitting is not possible: the original file is missing.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /apply elevation model again|not available afterwards/ })).toBeNull()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeEnabled()
  })

  it('200 already_split shows an info toast and stays', async () => {
    mocks.apiClient.mockResolvedValueOnce({ status: 'already_split' })
    renderControls(check())
    await confirmSplit()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'The activity is already split at this point.',
      }),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
    expect(invalidatedKey(['activity', ACTIVITY_ID])).toBe(true)
  })

  it('202 then done: invalidates both parts and navigates to part 2', async () => {
    const view = await startOneStep(renderControls())
    expect(invalidatedKey(['activity-value-check', ACTIVITY_ID])).toBe(true)
    expect(qc.getQueryData(['activity-value-check-expect', ACTIVITY_ID])).toEqual(expect.any(Number))
    act(() => view.update(splitCheck('pending', false)))
    act(() => view.update(splitCheck('pending', true)))
    expect(mocks.navigate).not.toHaveBeenCalled()
    invalidated = []
    act(() => view.update(check({ effective_source: 'dem' })))
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith(`/activities/${PART2_ID}`))
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success', title: 'Activity split' }))
    expect(invalidatedKey(['activity', PART2_ID])).toBe(true)
    expect(invalidatedKey(['activity-track', ACTIVITY_ID])).toBe(true)
    expect(mocks.fetchActivity).not.toHaveBeenCalled()
  })

  it('failed after the split: warning, invalidations and navigation to part 2', async () => {
    const view = await startOneStep(renderControls())
    act(() => view.update(splitCheck('pending', false)))
    act(() => view.update(splitCheck('failed', true, 'coverage_partial')))
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith(`/activities/${PART2_ID}`))
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'warning',
      title: 'Split done, but the elevation model could not be applied to part 1 again',
      message: 'The elevation model does not cover the whole route.',
    })
    expect(invalidatedKey(['activity', PART2_ID])).toBe(true)
  })

  it('failed before the split: error toast, no navigation, controls unlocked', async () => {
    const view = await startOneStep(renderControls())
    act(() => view.update(splitCheck('pending', false)))
    act(() => view.update(splitCheck('failed', false, 'split_invalid')))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'error',
        title: 'Split failed, the activity is unchanged',
        message: 'The activity no longer allows splitting at this point.',
        duration: 0,
      }),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
    expect(screen.queryByText('Activity is being split …')).not.toBeInTheDocument()
    expect(screen.getByRole('slider')).toBeEnabled()
  })

  it('transition gone unseen-done and part 2 exists: done path', async () => {
    mocks.fetchActivity.mockResolvedValueOnce({ id: PART2_ID })
    const view = await startOneStep(renderControls())
    act(() => view.update(splitCheck('pending', false)))
    act(() => view.update(check({ effective_source: 'dem' })))
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith(`/activities/${PART2_ID}`))
    expect(mocks.fetchActivity).toHaveBeenCalledWith(PART2_ID)
  })

  it('transition gone and part 2 missing (404): info toast, no navigation', async () => {
    mocks.fetchActivity.mockRejectedValueOnce(new ApiError(404, 'not found'))
    const view = await startOneStep(renderControls())
    act(() => view.update(splitCheck('pending', false)))
    act(() => view.update(check()))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'The second part was not found; please check the activity.',
      }),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
    expect(screen.queryByText('Activity is being split …')).not.toBeInTheDocument()
  })

  it('waits for a value check newer than the 202 before deciding', async () => {
    const view = await startOneStep(renderControls())
    // Same object as at the 202: nothing is decided yet.
    act(() => view.update(DEM_APPLIED))
    expect(mocks.fetchActivity).not.toHaveBeenCalled()
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
  })

  it('409 split_in_progress shows an info toast and follows the running split without leaving the editor', async () => {
    mocks.apiClient.mockRejectedValueOnce(
      problem(409, 'split_in_progress', {
        split: { split_at: SERVER_SPLIT_AT, new_activity_id: PART2_ID, done: false },
      }),
    )
    const view = renderControls(check())
    await confirmSplit()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: 'The activity is currently being split.' }),
    )
    expect(invalidatedKey(['activity-value-check', ACTIVITY_ID])).toBe(true)
    act(() => view.update(splitCheck('pending', false)))
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
    act(() => view.update(splitCheck('pending', true)))
    act(() => view.update(check({ effective_source: 'dem' })))
    // Not started here: a link to part 2 instead of navigating away.
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'success', title: 'Activity split', duration: 0 }),
      ),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
  })

  it('409 value_transition_pending says the split waits for the elevation change', async () => {
    mocks.apiClient.mockRejectedValueOnce(problem(409, 'value_transition_pending'))
    renderControls(check())
    await confirmSplit()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: "The activity's elevation is being changed; split it once the change is done.",
      }),
    )
    expect(invalidatedKey(['activity-value-check', ACTIVITY_ID])).toBe(true)
    expect(screen.queryByText('Activity is being split …')).not.toBeInTheDocument()
    expect(mocks.navigate).not.toHaveBeenCalled()
  })

  it('409 fusion_busy says the split can be repeated after the running fusion', async () => {
    mocks.apiClient.mockRejectedValueOnce(problem(409, 'fusion_busy'))
    renderControls(check())
    await confirmSplit()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Another fusion is still running',
        message: 'Try again once it has finished.',
      }),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
  })

  it('a split started elsewhere shows its own split point and ends with a link to part 2', async () => {
    // Point 150 (25 min), not the editor's split point 100.
    const at = '2026-01-02T08:25:00Z'
    const pending = (done: boolean) =>
      check({
        effective_source: 'dem',
        split_pending: true,
        transition: transition({ split: { split_at: at, new_activity_id: PART2_ID, done } }),
      })
    const view = renderControls(pending(false))
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
    expect(screen.getByRole('slider')).toHaveValue('150')
    expect(screen.getByRole('slider')).toBeDisabled()
    expect(screen.getAllByText('25:00').length).toBeGreaterThan(0)
    expect(mocks.splitIndexChange).toHaveBeenCalledWith(150)

    act(() => view.update(pending(true)))
    act(() => view.update(check({ effective_source: 'dem' })))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'success', title: 'Activity split', duration: 0 }),
      ),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
    const toast = mocks.addToast.mock.calls.at(-1)?.[0] as { action: { label: string; onClick: () => void } }
    expect(toast.action.label).toBe('Open part 2')
    toast.action.onClick()
    expect(mocks.navigate).toHaveBeenCalledWith(`/activities/${PART2_ID}`)
  })

  it('a split started elsewhere that failed after splitting links part 2 instead of navigating', async () => {
    const view = renderControls(splitCheck('pending', true))
    act(() => view.update(splitCheck('failed', true, 'coverage_partial')))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'warning',
          title: 'Split done, but the elevation model could not be applied to part 1 again',
          duration: 0,
        }),
      ),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
  })

  it('other errors keep the error toast', async () => {
    mocks.apiClient.mockRejectedValueOnce(problem(400, 'bad_request'))
    renderControls(check())
    await confirmSplit()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', title: 'Split failed' })),
    )
    expect(mocks.navigate).not.toHaveBeenCalled()
  })
})

describe('TrimSplitControls lock while splitting', () => {
  function renderIn(
    valueCheck: ValueCheck,
    opts: { mode?: 'trim' | 'split'; activeMapSelect?: 'start' | 'end' | 'split' | null } = {},
  ) {
    const onModeChange = vi.fn()
    const onSetFromMap = vi.fn()
    const props = {
      activity,
      streams,
      totalPoints: POINTS,
      trimStart: 0,
      trimEnd: POINTS - 1,
      onTrimStartChange: vi.fn(),
      onTrimEndChange: vi.fn(),
      splitIndex: SPLIT_INDEX,
      onSplitIndexChange: mocks.splitIndexChange,
      onSetFromMap,
      activeMapSelect: opts.activeMapSelect ?? null,
      onModeChange,
      initialMode: opts.mode ?? ('split' as const),
    }
    const view = render(<TrimSplitControls {...props} valueCheck={valueCheck} />, { wrapper: Wrapper })
    const update = (vc: ValueCheck) => view.rerender(<TrimSplitControls {...props} valueCheck={vc} />)
    return { onModeChange, onSetFromMap, update }
  }

  it('locks the switch to trimming while a split runs, and unlocks it when it ends', async () => {
    const { update } = renderIn(splitCheck('pending', false))
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Trim / Crop' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Trim / Crop' }))
    expect(screen.queryByText('Trim start and end')).not.toBeInTheDocument()

    act(() => update(splitCheck('failed', false, 'parse_failed')))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Trim / Crop' })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: 'Trim / Crop' }))
    expect(screen.getByText('Trim start and end')).toBeInTheDocument()
  })

  it('shows a split started elsewhere instead of the trim controls and drops a pending trim pick', () => {
    const { onModeChange, onSetFromMap } = renderIn(splitCheck('pending', false), {
      mode: 'trim',
      activeMapSelect: 'start',
    })
    expect(screen.queryByText('Trim start and end')).not.toBeInTheDocument()
    expect(screen.getByText('Activity is being split …')).toBeInTheDocument()
    expect(onModeChange).toHaveBeenCalledWith('split')
    // Toggling the active pick off: a map click must not trim during the split.
    expect(onSetFromMap).toHaveBeenCalledWith('start')
  })
})

describe('TrimSplitControls split in a recording group', () => {
  it('refreshes the details of the group members with both parts', async () => {
    const GROUP_ID = 'grp-0001'
    const SIBLING_ID = 'act-0009'
    qc.setQueryData(['recording-group', GROUP_ID], {
      id: GROUP_ID,
      members: [{ activity_id: ACTIVITY_ID }, { activity_id: SIBLING_ID }],
    })
    const grouped = { ...activity, recording_group_id: GROUP_ID } as Activity
    const props = {
      activity: grouped,
      streams,
      totalPoints: POINTS,
      trimStart: 0,
      trimEnd: POINTS - 1,
      onTrimStartChange: vi.fn(),
      onTrimEndChange: vi.fn(),
      splitIndex: SPLIT_INDEX,
      onSplitIndexChange: mocks.splitIndexChange,
      onSetFromMap: vi.fn(),
      activeMapSelect: null,
      initialMode: 'split' as const,
    }
    const view = render(<TrimSplitControls {...props} valueCheck={splitCheck('pending', true)} />, {
      wrapper: Wrapper,
    })
    invalidated = []
    act(() => view.rerender(<TrimSplitControls {...props} valueCheck={check({ effective_source: 'dem' })} />))
    await waitFor(() => expect(mocks.addToast).toHaveBeenCalled())
    expect(invalidatedKey(['activity', SIBLING_ID])).toBe(true)
    expect(invalidatedKey(['recording-group', GROUP_ID])).toBe(true)
  })
})
