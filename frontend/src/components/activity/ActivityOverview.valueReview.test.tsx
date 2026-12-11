import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, useLocation, useNavigationType } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import type { ValueCheck, ValueMetricState } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import ActivityOverview from './ActivityOverview'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(() => Promise.reject(new Error('no requests expected'))),
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: vi.fn(), removeToast: vi.fn(), clearGroup: vi.fn() }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/components/activity/ActivityContextCard', () => ({ default: () => null }))
vi.mock('@/components/activity/ActivitySourceTabs', () => ({ default: () => null }))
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
  exclude_from_heatmap: false,
  exclude_from_stats: false,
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

beforeEach(async () => {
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
