import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import { BallSportStats } from '@/components/activity/BallSportStats'
import DetectedLapsTable from '@/components/DetectedLapsTable'
import IntervalSection from '@/components/IntervalSection'

const user = vi.hoisted(() => ({ locale: 'de', units: 'metric' }))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => user }))
vi.mock('@/api/segments', () => ({
  fetchDetectedLaps: () =>
    Promise.resolve([{ lap_number: 1, elapsed_time_s: 200, distance_m: 2414, avg_speed_ms: 10 }]),
}))
vi.mock('@/api/enrichment', () => ({
  fetchActivityIntervals: () =>
    Promise.resolve([{ id: 'interval-1', segment_num: 1, duration_s: 60, avg_speed_ms: 10, intensity: 'hard' }]),
}))

function show(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{children}</QueryClientProvider>)
}

describe('distances and speeds of laps, intervals and ball sports', () => {
  beforeEach(() => {
    user.locale = 'de'
    user.units = 'metric'
  })

  it('shows detected laps in the units and language of the account', async () => {
    const { unmount } = show(<DetectedLapsTable activityId="activity-1" sportType="cycling" />)
    expect(await screen.findByText('2,41 km')).toBeInTheDocument()
    expect(screen.getByText('36,0 km/h')).toBeInTheDocument()
    unmount()

    user.locale = 'en'
    user.units = 'imperial'
    show(<DetectedLapsTable activityId="activity-1" sportType="cycling" />)
    expect(await screen.findByText('1.50 mi')).toBeInTheDocument()
    expect(screen.getByText('22.4 mph')).toBeInTheDocument()
  })

  it('shows the speed of intervals in the units of the account', async () => {
    user.units = 'imperial'
    show(<IntervalSection activityId="activity-1" sportType="cycling" />)
    expect(await screen.findByText('22,4 mph')).toBeInTheDocument()
  })

  it('shows ball speeds in the units of the account', () => {
    user.units = 'imperial'
    show(<BallSportStats activity={{ sport_type: 'tennis', max_ball_speed_ms: 50 } as Activity} />)
    expect(screen.getByText('111,8 mph')).toBeInTheDocument()
  })
})
