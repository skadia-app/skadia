import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import type { ValueCheck, ValueMetricState, ValueTransition } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { DataCorrectionsSection } from './DataCorrections'
import { ValueReviewSummary } from './ValueReviewSummary'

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

// Synthetic fixtures.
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
const hint = (overrides: Partial<ValueMetricState> = {}) =>
  metric({ candidates: [GPS], verdict: 'notable', reason_code: 'dist_differs', review_state: 'open', ...overrides })
const auto = (origin: 'auto' | 'device_rule' = 'auto') =>
  metric({
    effective_source: 'gps',
    effective_value: 17240,
    candidates: [GPS],
    verdict: 'impossible',
    reason_code: 'dist_lower_bound',
    decision: { source: 'gps', origin },
    review_state: 'open',
  })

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

function check(overrides: Partial<ValueCheck> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric(),
    elevation: metric({ effective_value: 120, file_value: 120 }),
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

function renderSummary(vc: ValueCheck, withSection = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <ValueReviewSummary valueCheck={vc} />
        {withSection && <DataCorrectionsSection activity={ACTIVITY} valueCheck={vc} />}
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const line = () => screen.getByRole('link').closest('p') as HTMLElement

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ValueReviewSummary', () => {
  it('renders nothing while nothing is open or running', () => {
    const { container } = renderSummary(check())
    expect(container).toBeEmptyDOMElement()
  })

  it('counts the open items in one plain line with one link', () => {
    renderSummary(check({ distance: auto(), elevation: hint(), moving_time: hint() }))
    expect(line()).toHaveTextContent('2 values look implausible · 1 corrected automatically Review')
    expect(line().className).not.toMatch(/bg-|border/)
    expect(line().querySelectorAll('button')).toHaveLength(0)
    expect(screen.getAllByRole('link')).toHaveLength(1)
  })

  it('uses the singular and names device-rule corrections and fallbacks apart', () => {
    renderSummary(
      check({
        distance: auto('device_rule'),
        elevation: metric({ fallback: true, review_state: 'open', reason_code: 'dem_unavailable' }),
        moving_time: hint(),
      }),
    )
    expect(line()).toHaveTextContent(
      '1 value looks implausible · 1 chosen source not available · 1 corrected by a device rule',
    )
  })

  it('reads in German with plural forms', async () => {
    await i18n.changeLanguage('de')
    renderSummary(check({ distance: auto(), elevation: hint(), moving_time: hint() }))
    expect(line()).toHaveTextContent('2 Werte wirken unplausibel · 1 automatisch korrigiert Prüfen')
  })

  it('names a running change, a split and the recompute', () => {
    renderSummary(
      check({
        elevation: metric({ split_pending: true, transition: transition() }),
        moving_time: metric({ transition: transition({ target_source: 'recording' }) }),
        recompute_pending: true,
      }),
    )
    expect(line()).toHaveTextContent(
      'Activity is being split … · Moving time is being changed … · Values are being updated …',
    )
  })

  it('puts a failed change first', () => {
    renderSummary(
      check({
        distance: hint(),
        elevation: metric({ transition: transition({ state: 'failed', failed_code: 'coverage_partial' }) }),
      }),
    )
    expect(line()).toHaveTextContent('Elevation could not be changed · 1 value looks implausible')
  })

  it('the link scrolls to the source selection and focuses the first affected group', () => {
    const scrolled: Element[] = []
    const original = Element.prototype.scrollIntoView
    Element.prototype.scrollIntoView = function (this: Element) {
      scrolled.push(this)
    }
    try {
      renderSummary(check({ elevation: hint({ candidates: [] }), moving_time: auto() }), true)
      const link = screen.getByRole('link', { name: /Review/ })
      expect(link).toHaveAttribute('href', '#value-check-corrections')
      const click = new MouseEvent('click', { bubbles: true, cancelable: true })
      fireEvent(link, click)
      expect(click.defaultPrevented).toBe(true)
      const group = document.getElementById('value-check-group-elevation')
      expect(document.activeElement).toBe(group)
      expect(scrolled).toHaveLength(1)
      // jsdom has no layout: the section heading counts as visible together with the group.
      expect(scrolled[0]).toBe(document.getElementById('value-check-corrections'))
    } finally {
      Element.prototype.scrollIntoView = original
    }
  })

  it.each([
    [
      'a failure listed before an earlier hint',
      () =>
        check({
          distance: hint(),
          elevation: metric({ transition: transition({ state: 'failed', failed_code: 'coverage_partial' }) }),
        }),
      'elevation',
    ],
    [
      'a hint listed before an earlier correction',
      () => check({ distance: auto(), moving_time: hint({ effective_value: 9973, file_value: 9973 }) }),
      'moving_time',
    ],
  ])('the link focuses the metric of the first listed part: %s', (_name, vc, expected) => {
    renderSummary(vc(), true)
    fireEvent.click(screen.getByRole('link', { name: /Review/ }))
    expect(document.activeElement).toBe(document.getElementById(`value-check-group-${expected}`))
  })

  it('the link keeps its default when the section is not on the page', () => {
    renderSummary(check({ distance: auto() }))
    const click = new MouseEvent('click', { bubbles: true, cancelable: true })
    fireEvent(screen.getByRole('link', { name: /Review/ }), click)
    expect(click.defaultPrevented).toBe(false)
  })
})
