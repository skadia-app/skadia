import '@testing-library/jest-dom/vitest'
import { i18n } from '@/i18n/i18n'
import { fmtNumber } from '@/lib/format'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity, StreamPoint } from '@/api/types'
import ActivityComparisonPage from './ActivityComparisonPage'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const mocks = vi.hoisted(() => ({
  fetchActivity: vi.fn(),
  fetchActivityStreams: vi.fn(),
  echartsSetOption: vi.fn(),
}))

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'en',
  units: 'imperial',
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'anon',
}))

vi.mock('@/api/activities', () => ({
  fetchActivity: mocks.fetchActivity,
  fetchActivityStreams: mocks.fetchActivityStreams,
}))

vi.mock('echarts/core', () => ({
  use: vi.fn(),
  init: vi.fn(() => ({
    setOption: mocks.echartsSetOption,
    resize: vi.fn(),
    dispose: vi.fn(),
  })),
}))

vi.mock('echarts/charts', () => ({ LineChart: {} }))
vi.mock('echarts/components', () => ({
  GridComponent: {},
  TooltipComponent: {},
  LegendComponent: {},
  DataZoomComponent: {},
}))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

vi.mock('maplibre-gl', () => {
  const api = {
    Map: vi.fn(() => ({
      addControl: vi.fn(),
      on: vi.fn(),
      remove: vi.fn(),
    })),
    NavigationControl: vi.fn(),
    LngLatBounds: vi.fn(() => ({
      extend: vi.fn(),
    })),
  }
  return { ...api, default: api }
})

const language = i18n.language

function activity(id: string, overrides: Partial<Activity> = {}): Activity {
  return {
    id,
    user_id: 'user-1',
    title: null,
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    started_at: '2026-05-31T08:00:00Z',
    created_at: '2026-05-31T08:00:00Z',
    updated_at: '2026-05-31T08:00:00Z',
    elapsed_time_s: 3600,
    distance_m: 1609.344,
    elevation_gain_m: 304.8,
    elevation_loss_m: 0,
    avg_speed_ms: 4.4704,
    avg_heart_rate: 150,
    max_heart_rate: 170,
    avg_power_w: 210,
    normalized_power_w: 220,
    avg_cadence: 84,
    tss: 42,
    is_indoor: false,
    tags: [],
    visibility: 'private',
    enrichment_status: 'done',
    needs_classification: false,
    has_gps: true,
    ...overrides,
  }
}

function streams(): StreamPoint[] {
  return [
    { time: '2026-05-31T08:00:00Z', distance_m: 0, speed_ms: 4.4704, altitude_m: 300 },
    { time: '2026-05-31T08:10:00Z', distance_m: 1609.344, speed_ms: 4.4704, altitude_m: 304.8 },
  ]
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/compare?ids=a,b']}>
        <Routes>
          <Route path="/compare" element={<ActivityComparisonPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('ActivityComparisonPage units', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    mocks.fetchActivity.mockImplementation((id: string) => Promise.resolve(activity(id)))
    mocks.fetchActivityStreams.mockResolvedValue(streams())
  })

  it('formats metric rows and chart axes with the active unit preference', async () => {
    renderPage()

    expect(await screen.findAllByText('1.0 mi')).toHaveLength(2)
    expect(screen.getAllByText('1,000 ft')).toHaveLength(2)
    expect(screen.getAllByText('10.0 mph')).toHaveLength(2)
    expect(screen.queryByText('1.6 km')).not.toBeInTheDocument()
    expect(screen.queryByText('305 m')).not.toBeInTheDocument()
    expect(screen.queryByText('16.1 km/h')).not.toBeInTheDocument()

    await waitFor(() => {
      expect(mocks.echartsSetOption).toHaveBeenCalled()
    })

    const option = mocks.echartsSetOption.mock.calls.at(-1)?.[0]
    expect(option.xAxis.name).toBe('mi')
    expect(option.yAxis.name).toBe('mph')
    expect(option.xAxis.axisLabel.formatter(0.5)).toBe(fmtNumber(0.5, 1))
    expect(option.yAxis.axisLabel.formatter(1000)).toBe(fmtNumber(1000))
    expect(option.series[0].data.at(-1)[0]).toBeCloseTo(1)
    expect(option.series[0].data.at(-1)[1]).toBeCloseTo(10)

    fireEvent.click(screen.getByRole('button', { name: /Höhe|Elevation/ }))

    await waitFor(() => {
      const altitudeOption = mocks.echartsSetOption.mock.calls.at(-1)?.[0]
      expect(altitudeOption.yAxis.name).toBe('ft')
      expect(altitudeOption.series[0].data.at(-1)[1]).toBeCloseTo(1000)
    })
  })
})

describe('ActivityComparisonPage computed values', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'metric'
    mocks.fetchActivityStreams.mockResolvedValue(streams())
  })

  const row = async (label: string) => {
    const header = await screen.findByRole('cell', { name: label })
    return within(header.closest('tr') as HTMLTableRowElement)
      .getAllByRole('cell')
      .slice(1)
      .map(cell => cell.textContent)
  }

  it('shows computed load and normalized power with the precedence of the activity page', async () => {
    mocks.fetchActivity.mockImplementation((id: string) =>
      Promise.resolve(
        activity(
          id,
          id === 'a'
            ? // The device delivered neither value.
              { tss: null, normalized_power_w: null, computed_tss: 71, computed_np_w: 233 }
            : { tss: 42, normalized_power_w: 220, computed_tss: 55, computed_np_w: 199 },
        ),
      ),
    )

    renderPage()

    expect(await row('TSS')).toEqual(['71', '55'])
    expect(await row('NP')).toEqual(['233 W', '220 W'])
  })

  it('marks a load that is being recalculated and reads it again until it is done', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const answers = [
        { computed_tss: 71, load_recompute_pending: true },
        { computed_tss: 71, load_recompute_pending: true },
        // A refresh that fails takes nothing away.
        new Error('offline'),
        { computed_tss: 58 },
      ]
      let reads = 0
      mocks.fetchActivity.mockImplementation((id: string) => {
        const answer = id === 'a' ? answers[Math.min(reads++, 3)] : { computed_tss: 55 }
        return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(activity(id, answer))
      })

      renderPage()

      expect(await row('TSS')).toEqual([`71${i18n.t('activityStats.recomputePending')}`, '55'])
      for (const _ of ['still pending', 'failed']) {
        await act(() => vi.advanceTimersByTimeAsync(10_000))
        expect(await row('TSS')).toEqual([`71${i18n.t('activityStats.recomputePending')}`, '55'])
      }
      await act(() => vi.advanceTimersByTimeAsync(10_000))
      expect(await row('TSS')).toEqual(['58', '55'])

      // Nothing is read any more once the new value is there.
      await act(() => vi.advanceTimersByTimeAsync(60_000))
      expect(mocks.fetchActivity).toHaveBeenCalledTimes(5)
    } finally {
      vi.useRealTimers()
    }
  })

  it('shows no load of zero, as the activity page does', async () => {
    mocks.fetchActivity.mockImplementation((id: string) =>
      Promise.resolve(activity(id, id === 'a' ? { computed_tss: 0, tss: 42 } : { computed_tss: null, tss: 0 })),
    )

    renderPage()

    expect(await row('TSS')).toEqual(['\u2014', '\u2014'])
  })
})

describe('ActivityComparisonPage chart tooltip numbers', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
    await i18n.changeLanguage('de')
    mocks.fetchActivity.mockImplementation((id: string) => Promise.resolve(activity(id)))
    mocks.fetchActivityStreams.mockResolvedValue(streams().map(point => ({ ...point, heart_rate: 150, power_w: 200 })))
  })
  afterEach(() => i18n.changeLanguage(language))

  const tooltip = (x: number, y: number) =>
    mocks.echartsSetOption.mock.calls
      .at(-1)?.[0]
      .tooltip.formatter([{ seriesName: 'Tour', value: [x, y], color: '#3b82f6' }]) as string

  it.each([
    ['Höhe', 2240.515655557242, '2.241 m'],
    ['Herzfrequenz', 151.6, '152 bpm'],
    ['Leistung', 1234.4, '1.234 W'],
  ])('writes the values of the tab %s with their unit', async (tab, value, text) => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: tab }))

    await waitFor(() => expect(tooltip(4.35, value)).toContain(`<b>${text}</b>`))
    expect(tooltip(4.35, value)).toMatch(/^4,35 km<br/)
    expect(tooltip(4.35, NaN)).toContain('<b>\u2014</b>')

    fireEvent.click(screen.getByRole('button', { name: i18n.t('activityComparison.xMode.time') }))
    await waitFor(() => expect(tooltip(4.35, value)).toMatch(/^4,4 min<br/))
  })
})

describe('ActivityComparisonPage chart tooltip text', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.fetchActivity.mockImplementation((id: string) => Promise.resolve(activity(id, { title: MARKUP_NAME })))
    mocks.fetchActivityStreams.mockResolvedValue(streams())
  })

  it('shows an activity title with markup as text', async () => {
    renderPage()

    await waitFor(() => {
      const option = mocks.echartsSetOption.mock.calls.at(-1)?.[0]
      expect(option?.series?.[0]?.name).toBe(MARKUP_NAME)
    })
    const option = mocks.echartsSetOption.mock.calls.at(-1)?.[0]
    expectMarkupNameAsText(
      option.tooltip.formatter([{ seriesName: option.series[0].name, value: [1, 10], color: '#3b82f6' }]),
    )
  })
})
