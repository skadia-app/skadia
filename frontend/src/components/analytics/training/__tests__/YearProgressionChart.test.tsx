import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { useRef } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import YearProgressionChart from '../YearProgressionChart'

const api = vi.hoisted(() => ({ fetchYearProgression: vi.fn(), fetchYearProgressionRolling: vi.fn() }))
vi.mock('@/api/analytics', () => api)
vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn(async () => []) }))
vi.mock('@/lib/globalSportSettings', () => ({ useGlobalSportSettings: () => ({ hideUnused: false }) }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))
vi.mock('@/hooks/useECharts', () => ({ useECharts: () => useRef<HTMLDivElement>(null) }))
vi.mock('echarts/core', () => ({
  use: vi.fn(),
  connect: vi.fn(),
  init: vi.fn(() => ({ setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn(), on: vi.fn(), off: vi.fn() })),
}))
vi.mock('../chartBrushZoom', async importOriginal => ({
  ...(await importOriginal<typeof import('../chartBrushZoom')>()),
  bindLineXBrushZoom: () => () => {},
}))

global.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}

function year(value: number) {
  const monthly = [value, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
  return { year: value, monthly, cumulative: monthly.map(() => value), total: value }
}

function show(url = '/analytics/training') {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[url]}>
        <YearProgressionChart />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  api.fetchYearProgression.mockResolvedValue({
    metric: 'distance_m',
    best_year: 2026,
    years: [year(2022), year(2023), year(2024), year(2025), year(2026)],
  })
  api.fetchYearProgressionRolling.mockResolvedValue({ metric: 'distance_m', best_year: 0, years: [] })
})

describe('YearProgressionChart', () => {
  it('asks for the same figures in the large view as on the page', async () => {
    show('/analytics/training?sport_type=cycling%3Aroad&country=AT')
    await screen.findByRole('button', { name: '2026' })

    fireEvent.click(screen.getByRole('button', { name: 'Vollbild öffnen' }))
    await screen.findByRole('dialog')

    for (const [query] of api.fetchYearProgression.mock.calls) {
      expect(Object.fromEntries(new URLSearchParams(query as string))).toEqual({
        metric: 'distance_m',
        sport_type: 'cycling:road',
        country: 'AT',
      })
    }
  })
})
