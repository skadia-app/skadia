import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ValueCheck, ValueMetricState, ValueTransition } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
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
const PRELIMINARY = {
  verdict: 'impossible' as const,
  reason_code: 'dist_lower_bound',
  reason_params: { file_value: 12130, lower_bound_m: 13000 },
  suggested: { source: 'gps' as const },
}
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

const onOpen = vi.fn()

function renderSummary(vc: ValueCheck) {
  return render(<ValueReviewSummary valueCheck={vc} onOpen={onOpen} />)
}

const line = () => screen.getByRole('button').closest('p') as HTMLElement

beforeEach(async () => {
  await i18n.changeLanguage('en')
  onOpen.mockReset()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ValueReviewSummary', () => {
  it('renders nothing while nothing is open or running', () => {
    const { container } = renderSummary(check())
    expect(container).toBeEmptyDOMElement()
  })

  it('counts several open items in one plain line with one button', () => {
    renderSummary(check({ distance: auto(), elevation: hint(), moving_time: hint() }))
    expect(line()).toHaveTextContent('2 values look implausible · 1 corrected automatically Review')
    expect(line().className).not.toMatch(/bg-|border/)
    expect(screen.getAllByRole('button')).toHaveLength(1)
    expect(screen.queryByRole('link')).toBeNull()
  })

  it('names the value of a single finding instead of counting it', () => {
    renderSummary(check({ distance: hint({ suggested: { source: 'gps' } }) }))
    expect(line()).toHaveTextContent('Distance looks implausible: 12.1 km, suggested 17.2 km Review')
  })

  it('names a single finding without a suggestion', () => {
    renderSummary(check({ distance: hint() }))
    expect(line()).toHaveTextContent('Distance looks implausible: 12.1 km Review')
  })

  it('names a single preliminary finding of an activity that was not checked yet', () => {
    renderSummary(check({ distance: metric({ candidates: [GPS], preliminary: PRELIMINARY }) }))
    expect(line()).toHaveTextContent('Distance: not checked yet, 12.1 km looks implausible, suggested 17.2 km Review')
  })

  it('counts several preliminary findings apart from hints', () => {
    renderSummary(
      check({
        distance: metric({ candidates: [GPS], preliminary: PRELIMINARY }),
        elevation: metric({ preliminary: { ...PRELIMINARY, suggested: null } }),
        moving_time: hint(),
      }),
    )
    expect(line()).toHaveTextContent(
      'Moving time looks implausible: 3h 22min · 2 values look implausible (not checked yet) Review',
    )
  })

  it('names device-rule corrections and fallbacks apart', () => {
    renderSummary(
      check({
        distance: auto('device_rule'),
        elevation: metric({ fallback: true, review_state: 'open', reason_code: 'dem_unavailable' }),
        moving_time: auto(),
      }),
    )
    expect(line()).toHaveTextContent(
      '1 chosen source not available · 1 corrected automatically · 1 corrected by a device rule',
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
    expect(line()).toHaveTextContent('Elevation could not be changed · Distance looks implausible: 12.1 km')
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
    ['the recompute alone', () => check({ recompute_pending: true }), null],
  ])('the button opens the dialog at the metric of the first listed part: %s', (_name, vc, expected) => {
    renderSummary(vc())
    fireEvent.click(screen.getByRole('button', { name: /Review/ }))
    expect(onOpen).toHaveBeenCalledTimes(1)
    expect(onOpen).toHaveBeenCalledWith(expected)
  })

  it('marks the button as opening a dialog', () => {
    renderSummary(check({ distance: auto() }))
    expect(screen.getByRole('button', { name: /Review/ })).toHaveAttribute('aria-haspopup', 'dialog')
  })
})

describe('ValueReviewSummary when status polling stopped', () => {
  const refreshStatus = vi.fn()

  it('says the status is stale and refreshes it', () => {
    render(<ValueReviewSummary valueCheck={check()} onOpen={onOpen} polling={{ stopped: true, refreshStatus }} />)
    const p = screen.getByText(/The status is no longer updated automatically/)
    expect(p).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Refresh status' }))
    expect(refreshStatus).toHaveBeenCalledTimes(1)
    // Nothing open: no link to the dialog.
    expect(screen.queryByRole('button', { name: 'Review' })).toBeNull()
  })

  it('adds the stale status after the open findings', () => {
    render(
      <ValueReviewSummary
        valueCheck={check({ distance: hint() })}
        onOpen={onOpen}
        polling={{ stopped: true, refreshStatus }}
      />,
    )
    expect(screen.getByRole('button', { name: 'Review' }).closest('p')).toHaveTextContent(
      'Distance looks implausible: 12.1 km Review · The status is no longer updated automatically Refresh status',
    )
  })

  it('renders nothing while polling runs and nothing is open', () => {
    const { container } = render(
      <ValueReviewSummary valueCheck={check()} onOpen={onOpen} polling={{ stopped: false, refreshStatus }} />,
    )
    expect(container).toBeEmptyDOMElement()
  })
})
