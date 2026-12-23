import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'

// ── ECharts mocks ─────────────────────────────────────────────────────────────

vi.mock('echarts/core', () => ({
  default: undefined,
  use: vi.fn(),
  init: vi.fn(() => ({
    setOption: vi.fn(),
    resize: vi.fn(),
    dispose: vi.fn(),
    on: vi.fn(),
    off: vi.fn(),
    dispatchAction: vi.fn(),
  })),
  graphic: {
    LinearGradient: class {
      constructor() {}
    },
  },
}))
vi.mock('echarts/charts', () => ({
  BarChart: {},
  LineChart: {},
  ScatterChart: {},
}))
vi.mock('echarts/components', () => ({
  GridComponent: {},
  TooltipComponent: {},
  LegendComponent: {},
  MarkPointComponent: {},
  MarkLineComponent: {},
  DataZoomComponent: {},
}))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))
vi.mock('@/hooks/useECharts', async () => {
  const { useRef } = await import('react')
  return { useECharts: () => useRef(null) }
})

// ── DateRangePicker mock (avoid complex calendar DOM) ─────────────────────────

vi.mock('@/components/DateRangePicker', () => ({
  default: () => null,
}))

// ── Changepoints mock ─────────────────────────────────────────────────────────

vi.mock('@/components/analytics/ChangepointMarkers', () => ({
  useChangepoints: () => [],
  changepointsToMarkLines: () => [],
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))

// ── API mocks ─────────────────────────────────────────────────────────────────

vi.mock('@/api/analytics', () => ({
  fetchHRVAnalysis: vi.fn(),
  fetchHRVCorrelation: vi.fn(),
  fetchSleepAnalysis: vi.fn(),
  fetchWeightAnalysis: vi.fn(),
  fetchHealthStress: vi.fn(),
  fetchHealthBloodPressure: vi.fn(),
  fetchHealthSpO2: vi.fn(),
  fetchHealthFitnessAge: vi.fn(),
  fetchActivityGlucose: vi.fn(),
  fetchHealthMetrics: vi.fn(),
}))

// ── Component under test ──────────────────────────────────────────────────────

import HealthTab from '../HealthTab'
import * as analytics from '@/api/analytics'

const chartsWithParams = {
  hrv: vi.mocked(analytics.fetchHRVAnalysis),
  hrvCorrelation: vi.mocked(analytics.fetchHRVCorrelation),
  sleep: vi.mocked(analytics.fetchSleepAnalysis),
  weight: vi.mocked(analytics.fetchWeightAnalysis),
}
const chartsWithDates = {
  stress: vi.mocked(analytics.fetchHealthStress),
  bloodPressure: vi.mocked(analytics.fetchHealthBloodPressure),
  spo2: vi.mocked(analytics.fetchHealthSpO2),
  fitnessAge: vi.mocked(analytics.fetchHealthFitnessAge),
  glucose: vi.mocked(analytics.fetchActivityGlucose),
}

/** Range of the last request of each chart. */
function requestedRanges() {
  const ranges: Record<string, { from: string | null; to?: string | null } | undefined> = {}
  for (const [name, fetch] of Object.entries(chartsWithParams)) {
    const call = fetch.mock.lastCall
    const params = new URLSearchParams(call?.[0])
    ranges[name] = call && { from: params.get('from'), to: params.get('to') }
  }
  for (const [name, fetch] of Object.entries(chartsWithDates)) {
    // The latest values ask for blood pressure without an end.
    const call = [...(fetch.mock.calls as [string, string?][])].reverse().find(([, to]) => to)
    ranges[name] = call && { from: call[0], to: call[1] }
  }
  return ranges
}

function everyChart(range: { from: string; to: string }) {
  return Object.fromEntries(Object.keys({ ...chartsWithParams, ...chartsWithDates }).map(name => [name, range]))
}

describe('HealthTab range', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    const empty = { points: [] } as never
    for (const fetch of Object.values(chartsWithParams)) fetch.mockResolvedValue(empty)
    for (const fetch of Object.values(chartsWithDates)) fetch.mockResolvedValue([])
    vi.mocked(analytics.fetchHealthMetrics).mockResolvedValue([])
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <HealthTab />
        </QueryClientProvider>
      </MemoryRouter>,
    )
  })

  it('has one picker that sets the range of every chart', async () => {
    await waitFor(() => expect(requestedRanges()).toEqual(everyChart({ from: '2026-05-16', to: '2026-06-15' })))
    fireEvent.click(screen.getByRole('button', { name: 'Letzte 7 Tage' }))
    await waitFor(() => expect(requestedRanges()).toEqual(everyChart({ from: '2026-06-08', to: '2026-06-15' })))
    expect(screen.getAllByRole('button', { name: /Tage|Jahr/ })).toHaveLength(4)
  })

  it('keeps the latest values when the range changes', async () => {
    await waitFor(() => expect(analytics.fetchHealthMetrics).toHaveBeenCalledTimes(1))
    fireEvent.click(screen.getByRole('button', { name: '90 Tage' }))
    await waitFor(() => expect(requestedRanges()).toEqual(everyChart({ from: '2026-03-17', to: '2026-06-15' })))
    expect(analytics.fetchHealthMetrics).toHaveBeenCalledTimes(1)
  })

  it('shows a chart without data as one line', async () => {
    const text = await screen.findByText('Keine Stressdaten vorhanden')
    expect(text.closest('section')?.children).toHaveLength(2)
  })
})
