import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import '@testing-library/jest-dom'
import '@/i18n/i18n'
import { i18n } from '@/i18n/i18n'

const mockUserPrefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' }))
const mockDiveInfo = vi.hoisted(() => ({ value: null as DiveInfo | null }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

vi.mock('@/api/activities', () => ({
  fetchDiveInfo: vi.fn(() => Promise.resolve(mockDiveInfo.value)),
}))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: () => vi.fn(),
}))

import { DiveDecoPanel } from '../DiveDecoPanel'
import { DiveStats } from '../DiveStats'
import { GlucoseChartPanel } from '../GlucoseChartPanel'
import { JumpSection } from '../JumpSection'
import { RadarDensityChart } from '../RadarDensityChart'
import { RadarSummary } from '../RadarSummary'
import { WorkoutOverview } from '../WorkoutOverview'
import type { Activity, ActivityEvent, ActivityJump, DiveInfo, StreamPoint, Workout } from '@/api/types'

function renderWithQueryClient(children: ReactNode) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={queryClient}>{children}</QueryClientProvider>)
}

describe('special activity panels i18n and units', () => {
  beforeEach(async () => {
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
    mockDiveInfo.value = null
    await i18n.changeLanguage('de')
  })

  it('localizes the radar summary sentence', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'

    const events = [
      { radar_threat_count: 1, radar_threat_level_max: 1 },
      { radar_threat_count: 2, radar_threat_level_max: 3 },
    ] as ActivityEvent[]

    render(<RadarSummary events={events} />)

    expect(screen.getByText(/Radar: 3 vehicles detected/)).toBeInTheDocument()
    expect(screen.getByText(/\(max\. threat level: 3\)/)).toBeInTheDocument()
  })

  it('localizes the radar density panel controls', () => {
    const streams = [
      { time: '2026-01-01T00:00:00Z', distance_m: 0, radar_vehicle_count: 1, radar_nearest_range_m: 8 },
      { time: '2026-01-01T00:01:00Z', distance_m: 100, radar_vehicle_count: 2, radar_nearest_range_m: 20 },
    ] as StreamPoint[]

    render(<RadarDensityChart streams={streams} />)

    expect(screen.getByText('Radar - Fahrzeugdichte')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Distanz' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Zeit' })).toBeInTheDocument()
  })

  it('localizes glucose panel text', () => {
    const streams = [
      { time: '2026-01-01T00:00:00Z', glucose_mg_dl: 120 },
      { time: '2026-01-01T00:01:00Z', glucose_mg_dl: 180 },
    ] as StreamPoint[]

    render(<GlucoseChartPanel streams={streams} />)

    expect(screen.getByText('Blutzucker')).toBeInTheDocument()
    expect(screen.getByText('Erhöht (160-200)')).toBeInTheDocument()
    expect(screen.getByText(/Bewegungsbezogene Schwellen/)).toBeInTheDocument()
  })

  it('formats dive depths with user units and localizes dive labels', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    const activity = {
      max_depth_m: 10,
      avg_depth_m: 5,
      start_cns_pct: 1.2,
      end_cns_pct: 3.4,
    } as Activity
    const diveInfo = {
      po2_stats: {
        min_po2: 0.8,
        min_po2_depth_m: 10,
        max_po2: 1.3,
        max_po2_depth_m: 20,
      },
    } as DiveInfo

    render(<DiveStats activity={activity} diveInfo={diveInfo} />)

    expect(screen.getByText('Max depth')).toBeInTheDocument()
    expect(screen.getByText('33 ft')).toBeInTheDocument()
    expect(screen.getByText('CNS end')).toBeInTheDocument()
    expect(screen.getByText('1.30 bar @ 66 ft')).toBeInTheDocument()
  })

  it('writes dive depths, loads and oxygen pressures with the decimal sign of the language', () => {
    const activity = { max_depth_m: 10, start_cns_pct: 1.2 } as Activity
    const diveInfo = { po2_stats: { min_po2: 0.8, max_po2: 1.3, max_po2_depth_m: 20 } } as DiveInfo

    render(<DiveStats activity={activity} diveInfo={diveInfo} />)

    expect(screen.getByText('10,0 m')).toBeInTheDocument()
    expect(screen.getByText('1,2 %')).toBeInTheDocument()
    expect(screen.getByText('0,80 bar')).toBeInTheDocument()
    expect(screen.getByText('1,30 bar @ 20,0 m')).toBeInTheDocument()
  })

  it('shows dive entry and exit times in the time zone of the activity', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'

    const activity = {
      started_at: '2026-01-10T01:05:00Z',
      ended_at: '2026-01-10T01:50:00Z',
      timezone: 'Asia/Tokyo',
    } as Activity

    render(<DiveStats activity={activity} />)

    expect(screen.getByText('10:05 AM')).toBeInTheDocument()
    expect(screen.getByText('10:50 AM')).toBeInTheDocument()
  })

  it('formats dive deco density and setpoint depths with selected user units', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    mockDiveInfo.value = {
      gases: [],
      settings: {
        activity_id: 'activity-1',
        gf_low: 30,
        gf_high: 85,
        water_type: 'fresh',
        water_density: 1.025,
        deco_model: 'ZH-L16C',
        po2_warn: 1.4,
        po2_critical: 1.6,
        po2_deco: 1.6,
        safety_stop_enabled: true,
        safety_stop_time_s: 180,
        repeat_dive_interval_s: 0,
        ccr_low_setpoint: 0.7,
        ccr_low_setpoint_depth_m: 10,
        ccr_high_setpoint: 1.3,
        ccr_high_setpoint_depth_m: 20,
      },
    }

    renderWithQueryClient(<DiveDecoPanel activityId="activity-1" streams={[]} />)

    expect(await screen.findByText('Equipment & settings')).toBeInTheDocument()
    expect(screen.getByText('64.0 lb/ft³')).toBeInTheDocument()
    expect(screen.getByText(/Low: 0\.70 bar @ 33 ft/)).toBeInTheDocument()
    expect(screen.getByText(/High: 1\.30 bar @ 66 ft/)).toBeInTheDocument()
    expect(screen.queryByText('1.025 kg/l')).not.toBeInTheDocument()
  })

  it('formats jump height and speed with user units', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    const jumps = [
      {
        timestamp: 'jump-1',
        height_m: 2,
        hang_time_s: 0.8,
        speed_ms: 10,
        score: 91,
      },
    ] as ActivityJump[]

    render(<JumpSection jumpCount={1} jumps={jumps} />)
    fireEvent.click(screen.getByRole('button', { name: /Jumps: 1/ }))

    expect(screen.getByText('Hang time')).toBeInTheDocument()
    expect(screen.getByText('6.6 ft')).toBeInTheDocument()
    expect(screen.getByText('22.4 mph')).toBeInTheDocument()
  })

  it('formats workout distance steps with user units', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    const workout = {
      id: 'workout-1',
      name: 'Tempo',
      steps: [
        {
          message_index: 0,
          intensity: 0,
          duration_type: 1,
          duration_value: 160934,
        },
      ],
    } as Workout

    render(<WorkoutOverview workout={workout} />)

    expect(screen.getByText('Workout: Tempo')).toBeInTheDocument()
    expect(screen.getByText('1.00 mi')).toBeInTheDocument()
  })

  it('draws workout steps with the meaning of their FIT values', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'

    const workout = {
      id: 'workout-1',
      steps: [
        { message_index: 0, duration_type: 0, duration_value: 60_000, intensity: 2 },
        { message_index: 1, duration_type: 1, duration_value: 100_000, intensity: 0 },
        { message_index: 2, duration_type: 0, duration_value: 60_000, intensity: 1 },
        { message_index: 3, duration_type: 6, duration_value: 1, target_value: 5 },
        { message_index: 4, duration_type: 0, duration_value: 60_000, intensity: 3 },
      ],
    } as Workout

    render(<WorkoutOverview workout={workout} />)

    // The repeat step has no bar of its own; it marks the step it returns to.
    expect(screen.getAllByTitle(/ — /).map(bar => bar.title)).toEqual([
      'Warm-up — 1 min',
      'Active — 1.00 km',
      'Rest — 1 min',
      'Cool-down — 1 min',
    ])
    expect(screen.getByTitle('Repeat from here').parentElement?.title).toBe('Active — 1.00 km')
  })

  it('draws every step, also a very short one and one without time or intensity', async () => {
    await i18n.changeLanguage('en')
    mockUserPrefs.locale = 'en'

    const workout = {
      id: 'workout-1',
      steps: [
        { message_index: 0, duration_type: 0, duration_value: 3_600_000, intensity: 0 },
        { message_index: 1, duration_type: 0, duration_value: 1_000, intensity: 1 },
        { message_index: 2, duration_type: 0 },
        { message_index: 3, duration_type: 29, duration_value: 8, exercise_category: 28 },
        { message_index: 4, duration_type: 5, step_name: 'Stretch' },
        { message_index: 5, duration_type: 6, duration_value: 1, target_value: 3 },
        { message_index: 6, duration_type: 6, duration_value: 0, target_value: 2 },
      ],
    } as Workout

    const { container } = render(<WorkoutOverview workout={workout} />)

    const bars = Array.from(container.querySelectorAll<HTMLElement>('.h-20 > div'))
    expect(bars.map(bar => bar.title)).toEqual(['Active — 1h', 'Rest — 1s', '', 'Squat — 8 reps', 'Stretch — Open'])
    expect(bars.every(bar => bar.style.minWidth === '4px')).toBe(true)
    // Without an intensity a bar is neutral, not drawn as work.
    expect(bars[3]).toHaveClass('bg-neutral-400')
    expect(screen.getAllByTitle('Repeat from here').map(mark => mark.parentElement?.title)).toEqual([
      'Active — 1h',
      'Rest — 1s',
    ])
  })
})
