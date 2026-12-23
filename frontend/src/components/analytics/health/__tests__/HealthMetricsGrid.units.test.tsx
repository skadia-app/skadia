import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import HealthMetricsGrid from '../HealthMetricsGrid'
import { fetchHealthBloodPressure, fetchHealthMetrics } from '@/api/analytics'

const mocks = vi.hoisted(() => ({
  userPrefs: { locale: 'en', units: 'imperial' as 'metric' | 'imperial' },
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mocks.userPrefs,
  useAccountToday: () => '2026-06-15',
}))

vi.mock('@/hooks/useECharts', async () => {
  const { useRef } = await import('react')
  return { useECharts: () => useRef(null) }
})

vi.mock('echarts/core', () => ({ use: vi.fn() }))
vi.mock('echarts/charts', () => ({ LineChart: {} }))
vi.mock('echarts/components', () => ({ GridComponent: {}, TooltipComponent: {} }))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

vi.mock('@/api/analytics', () => ({
  fetchHealthMetrics: vi.fn(),
  fetchHealthBloodPressure: vi.fn(),
}))

const fetchHealthMetricsMock = vi.mocked(fetchHealthMetrics)

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('HealthMetricsGrid unit preferences', () => {
  beforeEach(async () => {
    fetchHealthMetricsMock.mockReset()
    vi.mocked(fetchHealthBloodPressure).mockResolvedValue([])
    mocks.userPrefs.locale = 'en'
    mocks.userPrefs.units = 'imperial'
    await i18n.changeLanguage('en')
  })

  it('formats backend weight metrics with the active unit preference', async () => {
    fetchHealthMetricsMock.mockResolvedValue([
      {
        name: 'weight',
        current: 70,
        unit: 'kg',
        trend: 0,
        points: [{ date: '2026-05-31', value: 70 }],
      },
    ])

    render(<HealthMetricsGrid />, { wrapper })

    expect(await screen.findByText('154.3')).toBeInTheDocument()
    expect(screen.getByText('lb')).toBeInTheDocument()
    expect(screen.queryByText('kg')).not.toBeInTheDocument()
  })

  it('shows each value with its day', async () => {
    await i18n.changeLanguage('de')
    mocks.userPrefs.locale = 'de'
    const points = [{ date: '2024-05-31', value: 1 }]
    fetchHealthMetricsMock.mockResolvedValue([
      { name: 'sleep_duration', current: 432.6, unit: 'min', trend: 0, points },
      { name: 'steps', current: 8432, unit: 'steps', trend: 12, points },
    ])
    vi.mocked(fetchHealthBloodPressure).mockResolvedValue([
      { calendar_date: '2024-06-01', systolic: 128, diastolic: 82 },
      { calendar_date: '2024-06-02', systolic: 121, diastolic: 78 },
    ] as Awaited<ReturnType<typeof fetchHealthBloodPressure>>)

    render(<HealthMetricsGrid />, { wrapper })

    expect(await screen.findByText('7:13 h')).toBeInTheDocument()
    expect(screen.getByText('Schritte')).toBeInTheDocument()
    expect(screen.getByText('8.432')).toBeInTheDocument()
    expect(screen.queryByText('steps')).not.toBeInTheDocument()
    expect(screen.getAllByText('31. Mai 2024')).toHaveLength(2)
    expect(screen.getByRole('img', { name: /\+12\s%/ })).toHaveTextContent('↑')
    expect(await screen.findByText('121/78')).toBeInTheDocument()
    expect(screen.getByText('2. Juni 2024')).toBeInTheDocument()
  })

  it('leaves the end of the range to the server, whose day is that of the account', async () => {
    fetchHealthMetricsMock.mockResolvedValue([])
    render(<HealthMetricsGrid />, { wrapper })
    await waitFor(() => expect(fetchHealthBloodPressure).toHaveBeenCalled())
    expect(vi.mocked(fetchHealthBloodPressure).mock.lastCall).toHaveLength(1)
    expect(fetchHealthMetricsMock.mock.lastCall?.[0]).toMatch(/^from=\d{4}-\d{2}-\d{2}$/)
  })

  it('shows blood pressure although the other values could not be loaded', async () => {
    fetchHealthMetricsMock.mockRejectedValue(new Error('offline'))
    vi.mocked(fetchHealthBloodPressure).mockResolvedValue([
      { calendar_date: '2024-06-02', systolic: 121, diastolic: 78 },
    ] as Awaited<ReturnType<typeof fetchHealthBloodPressure>>)
    render(<HealthMetricsGrid />, { wrapper })
    // The component repeats a failed request once.
    expect(await screen.findByText('121/78', {}, { timeout: 4000 })).toBeInTheDocument()
    expect(screen.getByRole('alert')).toBeInTheDocument()
  })
})
