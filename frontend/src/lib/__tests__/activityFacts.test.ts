import { describe, expect, it } from 'vitest'
import type { ActivitySummary } from '@/api/activitySummary'
import { activityFacts, activityPlaceText } from '@/lib/activityFacts'
import { formatDistance, formatElevation } from '@/lib/units'
import type { UnitFormatters } from '@/lib/useUnitFormatters'

const options = { locale: 'en-US', units: 'metric' } as const
const units = {
  options,
  formatDistance: (m: number) => formatDistance(m, options),
  formatElevationGain: (m: number | null | undefined) => (m ? `+${formatElevation(m, options)}` : null),
} as unknown as UnitFormatters

const summary = (fields: Partial<ActivitySummary>): ActivitySummary => ({
  id: 'activity-1',
  title: null,
  title_is_manual: false,
  started_at: '2026-05-31T10:00:00Z',
  sport_type: 'running',
  is_electric: false,
  is_indoor: false,
  is_virtual: false,
  has_gps: true,
  ...fields,
})

describe('activityFacts', () => {
  it('shows distance, climb, duration and pace of a run', () => {
    const facts = activityFacts(
      summary({ distance_m: 10_000, elevation_gain_m: 120, moving_time_s: 3000, avg_speed_ms: 10 / 3 }),
      units,
    )
    expect(facts.main).toEqual(['10.0 km', '+120 m', '50min'])
    expect(facts.averages).toEqual([expect.stringMatching(/^5:00/)])
  })

  it('leaves out what an indoor session has no value for', () => {
    const facts = activityFacts(
      summary({
        sport_type: 'training',
        has_gps: false,
        distance_m: 0,
        moving_time_s: 0,
        elapsed_time_s: 2700,
        avg_heart_rate: 118.4,
      }),
      units,
    )
    expect(facts).toEqual({ main: ['45min'], averages: ['118 bpm'] })
  })
})

describe('activityPlaceText', () => {
  it('joins start, end and region and names a round trip once', () => {
    const region = { start_state: 'Region', start_country: 'Land' }
    expect(activityPlaceText({ start_city: 'Nordstadt', end_city: 'Südstadt', ...region })).toBe(
      'Nordstadt → Südstadt · Region, Land',
    )
    expect(activityPlaceText({ start_city: 'Nordstadt', end_city: 'Nordstadt' })).toBe('Nordstadt')
    expect(activityPlaceText(region)).toBeNull()
  })
})
