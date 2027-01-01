import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { format } from 'date-fns'
import '@/i18n/i18n'
import CalendarPage from './CalendarPage'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useCurrentUserId: () => 'user-1',
  useAccountToday: () => '2026-07-13',
}))
vi.mock('@/api/stats', () => ({
  fetchPMC: async () => [{ date: format(new Date(), 'yyyy-MM-dd'), ctl: 0, atl: 0, tsb: 0, tss: 136.6 }],
}))
vi.mock('@/api/health', () => ({
  fetchHealthDailySummary: async () => [],
  fetchHealthSleep: async () => [{ calendar_date: format(new Date(), 'yyyy-MM-dd'), sleep_seconds: 27_000 }],
  fetchHealthHRV: async () => [],
}))
vi.mock('@/api/activities', () => ({
  fetchActivities: async () => ({
    activities: [1200, null, 0].map((moving, id) => ({
      id: String(id),
      started_at: format(new Date(), 'yyyy-MM-dd') + 'T09:00:00Z',
      sport_type: 'running',
      elapsed_time_s: 3600,
      moving_time_s: moving,
      timer_time_s: 2700,
    })),
  }),
}))

it('adds moving time to the week and falls back to duration only for absent movement', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByText('1:20')).toBeTruthy()
})

it('shows the time asleep of a night without stages', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByText('7,5h')).toBeTruthy()
})

// The activities of a list carry no load.
it('takes the load of the week from the training load curve', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByText('137')).toBeTruthy()
})

it('shows weekly load when no activity contributes distance or time', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryDefaults(['calendar-activities'], {
    staleTime: Infinity,
    initialData: {
      activities: [
        {
          id: 'load-only',
          started_at: format(new Date(), 'yyyy-MM-dd') + 'T09:00:00Z',
          sport_type: 'running',
          moving_time_s: 4800,
          counting: { totals: false, load: true },
        },
      ],
    },
  })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByText('137')).toBeTruthy()
  expect(screen.queryByText('1:20')).toBeNull()
})
