import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { PMCDataPoint } from '@/api/stats'
import { useCalendarWeeks } from './useCalendarData'

const mocks = vi.hoisted(() => ({ load: [] as PMCDataPoint[] }))

vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(async () => ({ activities: [] })) }))
vi.mock('@/api/stats', () => ({ fetchPMC: vi.fn(async () => mocks.load) }))
vi.mock('@/providers/UserProvider', () => ({ useAccountToday: () => '2027-03-10' }))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2027-03-10T12:00:00'))
})

afterEach(() => vi.useRealTimers())

// The load curve goes on without training after today, a Wednesday here.
it('shows the load of today for the current week and none for later weeks', async () => {
  mocks.load = [
    { date: '2027-03-07', ctl: 40, atl: 30, tsb: 10, tss: 0 },
    { date: '2027-03-10', ctl: 50, atl: 60, tsb: -10, tss: 80 },
    { date: '2027-03-14', ctl: 45, atl: 34, tsb: 11, tss: 0 },
    { date: '2027-03-21', ctl: 38, atl: 12, tsb: 26, tss: 0 },
  ]
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  const nextWeek = new Date(2027, 2, 17)
  const { result } = renderHook(() => useCalendarWeeks(nextWeek, false, []), { wrapper })

  await waitFor(() => expect(result.current.weekSummaries.at(-3)?.ctl).toBe(40))
  const [lastWeek, thisWeek, later] = result.current.weekSummaries.slice(-3)
  expect(lastWeek).toMatchObject({ ctl: 40, atl: 30, tsb: 10 })
  expect(thisWeek).toMatchObject({ ctl: 50, atl: 60, tsb: -10, totalTSS: 80 })
  expect(later).toMatchObject({ ctl: undefined, atl: undefined, tsb: undefined })
})
