import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import CalendarPage from './CalendarPage'

const mocks = vi.hoisted(() => ({
  activities: vi.fn(),
  pmc: vi.fn(),
  daily: vi.fn(),
  sleep: vi.fn(),
  hrv: vi.fn(),
  navigate: vi.fn(),
  chart: { setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() },
}))
vi.mock('@/api/activities', () => ({ fetchActivities: mocks.activities }))
vi.mock('@/api/stats', () => ({ fetchPMC: mocks.pmc }))
vi.mock('@/api/health', () => ({
  fetchHealthDailySummary: mocks.daily,
  fetchHealthSleep: mocks.sleep,
  fetchHealthHRV: mocks.hrv,
}))
vi.mock('@/components/calendar/useCalendarMaintenance', () => ({
  useCalendarMaintenance: () => ({ active: false, shown: false, entries: [], toggle: vi.fn() }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2028-03-08',
}))
vi.mock('@/lib/theme', () => ({ useTheme: () => ({ theme: 'light' }) }))
vi.mock('react-router-dom', async importOriginal => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useNavigate: () => mocks.navigate,
}))
vi.mock('echarts/core', () => ({ use: vi.fn(), init: () => mocks.chart }))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2028-03-08T12:00:00'))
  localStorage.removeItem('skadia-cal-health')
  mocks.activities.mockResolvedValue({
    activities: ['A', 'B', 'C', 'D'].map(id => ({
      id,
      title: `Activity ${id}`,
      started_at: '2028-03-08T10:00:00Z',
      timezone: 'UTC',
      sport_type: 'running',
      elapsed_time_s: 3600,
      moving_time_s: 1800,
    })),
  })
  mocks.pmc.mockResolvedValue([{ date: '2028-02-29', tss: 136.6 }])
  mocks.daily.mockResolvedValue([{ calendar_date: '2028-03-08', resting_heart_rate: 47, total_steps: 1200 }])
  mocks.sleep.mockResolvedValue([])
  mocks.hrv.mockResolvedValue([])
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})
afterEach(() => {
  vi.useRealTimers()
  vi.clearAllMocks()
  vi.unstubAllGlobals()
  localStorage.removeItem('skadia-cal-health')
})

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

it('requests eight Monday-to-Sunday weeks and moves by a whole view', async () => {
  setup()
  await waitFor(() =>
    expect(mocks.activities).toHaveBeenCalledWith(undefined, 500, 'started_at', 'desc', {
      dateFrom: '2028-01-17',
      dateTo: '2028-03-12',
    }),
  )
  expect(screen.getAllByRole('row')).toHaveLength(9)
  fireEvent.click(screen.getByRole('button', { name: '8 Wochen zurück' }))
  await waitFor(() =>
    expect(mocks.activities).toHaveBeenLastCalledWith(undefined, 500, 'started_at', 'desc', {
      dateFrom: '2027-11-22',
      dateTo: '2028-01-16',
    }),
  )
  fireEvent.click(screen.getByRole('button', { name: '8 Wochen vor' }))
  await waitFor(() =>
    expect(mocks.activities).toHaveBeenLastCalledWith(undefined, 500, 'started_at', 'desc', {
      dateFrom: '2028-01-17',
      dateTo: '2028-03-12',
    }),
  )
})

it('limits week cards, keeps navigation, and persists the health choice', async () => {
  setup()
  const card = await screen.findByRole('button', { name: /Activity A/ })
  expect(screen.queryByRole('button', { name: /Activity D/ })).not.toBeInTheDocument()
  expect(screen.getByText('+1 mehr')).toBeInTheDocument()
  expect(within(card).getByText('1h 00min')).toBeInTheDocument()
  fireEvent.click(card)
  expect(mocks.navigate).toHaveBeenCalledWith('/activities/A')
  expect(await screen.findByText('47')).toBeInTheDocument()
  fireEvent.click(screen.getByText('Gesundheitsdaten').closest('label')!.firstElementChild!)
  expect(localStorage.getItem('skadia-cal-health')).toBe('false')
  expect(screen.queryByText('47')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: /Activity A/ })).toBeInTheDocument()
})

it('does not request health when the saved choice is off', async () => {
  localStorage.setItem('skadia-cal-health', 'false')
  setup()
  await screen.findByRole('button', { name: /Activity A/ })
  expect(mocks.daily).not.toHaveBeenCalled()
  expect(mocks.sleep).not.toHaveBeenCalled()
  expect(mocks.hrv).not.toHaveBeenCalled()
})

it('loads the year calendar only on demand and preserves overlay interactions', async () => {
  const { container } = setup()
  await screen.findByRole('button', { name: /Activity A/ })
  expect(mocks.activities).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: 'Jahr' }))
  await waitFor(() =>
    expect(mocks.activities).toHaveBeenLastCalledWith(undefined, 1000, 'started_at', 'desc', {
      dateFrom: '2028-01-01',
      dateTo: '2028-12-31',
    }),
  )
  const day = within(container.querySelector<HTMLElement>('[data-calendar-day="2028-03-08"]')!)
  await day.findByText('Activity D')
  expect(day.getByText('+1')).toBeInTheDocument()
  fireEvent.click(day.getByText('8'))
  expect(day.getByRole('button', { name: '×' })).toBeInTheDocument()
  expect(within(day.getByRole('link', { name: /Activity D/ })).getByText('30min')).toBeInTheDocument()
  fireEvent.click(day.getByRole('link', { name: /Activity D/ }))
  expect(mocks.navigate).toHaveBeenCalledWith('/activities/D')
  fireEvent.mouseDown(document.body)
  expect(day.queryByRole('button', { name: '×' })).not.toBeInTheDocument()
  expect(container.querySelector('[data-calendar-day="2028-02-29"]')).toBeInTheDocument()
  fireEvent.click(screen.getByTitle('Nächstes Jahr'))
  expect(screen.getByTitle('Nächstes Jahr')).toBeDisabled()
})

it('queries year load only for the heatmap and disposes the chart when leaving it', async () => {
  const { unmount } = setup()
  await screen.findByRole('button', { name: /Activity A/ })
  fireEvent.click(screen.getByRole('button', { name: 'TSS-Heatmap' }))
  expect(mocks.pmc).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: 'Jahr' }))
  await waitFor(() => expect(mocks.pmc).toHaveBeenLastCalledWith('2028-01-01', '2028-12-31'))
  await waitFor(() =>
    expect(mocks.chart.setOption).toHaveBeenLastCalledWith(
      expect.objectContaining({
        visualMap: expect.objectContaining({ max: 137 }),
      }),
    ),
  )
  const option = mocks.chart.setOption.mock.lastCall![0]
  expect(option.series[0].data).toHaveLength(366)
  expect(option.series[0].data).toContainEqual(['2028-02-29', 137])
  expect(option.series[0].data).toContainEqual(['2028-03-08', 0])
  expect(option.calendar.range).toBe('2028')
  expect(mocks.activities).toHaveBeenCalledTimes(1)
  mocks.chart.dispose.mockClear()
  unmount()
  expect(mocks.chart.dispose).toHaveBeenCalledOnce()
})
