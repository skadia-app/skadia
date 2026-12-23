import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useRef, type ComponentType } from 'react'
import { HealthRangeProvider } from '@/components/analytics/filters/HealthRangeContext'
import type { EChartsTheme } from '@/hooks/useECharts'
import GlucoseChart from '../GlucoseChart'
import SpO2Chart from '../SpO2Chart'
import StressChart from '../StressChart'

const options: { xAxis?: { data?: string[] } }[] = []

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (build: (theme: EChartsTheme) => (typeof options)[number]) => {
    options.push(build({} as EChartsTheme))
    return useRef<HTMLDivElement>(null)
  },
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))

// The day of the account differs from the UTC day of the reading.
const reading = {
  calendar_date: '2026-06-14',
  measured_at_utc: '2026-06-15T01:00:00Z',
}

vi.mock('@/api/analytics', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/analytics')>()),
  fetchHealthStress: async () => [{ ...reading, stress_level: 30 }],
  fetchHealthSpO2: async () => [{ ...reading, spo2_pct: 96 }],
  fetchActivityGlucose: async () => [
    {
      ...reading,
      activity_id: 'a',
      started_at: reading.measured_at_utc,
      avg_glucose: 95,
    },
  ],
}))

describe('health charts', () => {
  beforeEach(() => {
    options.length = 0
  })

  it.each<[string, ComponentType]>([
    ['stress', StressChart],
    ['oxygen', SpO2Chart],
    ['glucose', GlucoseChart],
  ])('show %s on its local day', async (_, Chart) => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <HealthRangeProvider>
          <Chart />
        </HealthRangeProvider>
      </QueryClientProvider>,
    )
    await waitFor(() => expect(options.at(-1)?.xAxis?.data).toEqual(['2026-06-14']))
  })
})
