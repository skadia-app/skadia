import { estimatedRouteMinutes } from './routeSurfaceAggregation'
import { describe, expect, it } from 'vitest'
import type { ProfileDefaultsResponse } from '@/api/routes'
import { readProfileConfig, sameProfile, withProfileValue, type ProfileConfig } from './routingProfiles'

const defaults = {
  profile: 'hiking',
  uphill_cost: 7,
  allow_steps: true,
  max_mtb_scale: null,
  primary_cost: null,
} as ProfileDefaultsResponse

const hiking = (values: Partial<ProfileConfig> = {}): ProfileConfig => ({ profile: 'hiking', ...values })

describe('sameProfile', () => {
  it.each<[string, ProfileConfig, ProfileConfig, boolean]>([
    ['a default written out', hiking(), hiking({ uphill_cost: 7 }), true],
    ['the default snap distance written out', hiking(), hiking({ snap_threshold_m: 100 }), true],
    ['a real zero limit', hiking(), hiking({ max_mtb_scale: 0 }), false],
    [
      'reordered filters',
      hiking({ modifier_filters: { is_electric: true, is_indoor: false } }),
      hiking({ modifier_filters: { is_indoor: false, is_electric: true } }),
      true,
    ],
    ['an empty filter', hiking(), hiking({ modifier_filters: {} }), true],
    ['another value', hiking(), hiking({ uphill_cost: 8 }), false],
    ['a default switched off', hiking(), hiking({ allow_steps: false }), false],
    ['another profile', hiking(), { profile: 'mtb' }, false],
  ])('compares %s', (_, a, b, same) => {
    expect(sameProfile(a, b, defaults)).toBe(same)
    expect(sameProfile(b, a, defaults)).toBe(same)
  })

  it('compares the set values as long as the defaults are missing', () => {
    expect(sameProfile(hiking({ uphill_cost: 8 }), hiking({ uphill_cost: 8 }), undefined)).toBe(true)
    expect(sameProfile(hiking(), hiking({ uphill_cost: 7 }), undefined)).toBe(false)
  })
})

describe('withProfileValue', () => {
  it.each([-1, 0])('reopens the selected limit %d over a built-in ceiling', limit => {
    const base = { ...defaults, max_sac_scale: 3 }
    const selected = withProfileValue(hiking(), 'max_sac_scale', limit, base)
    const reopened = readProfileConfig(JSON.parse(JSON.stringify(selected)), 'hiking')
    expect(reopened).toEqual(hiking({ max_sac_scale: limit }))
    expect(sameProfile(selected, hiking(), base)).toBe(false)
  })

  it('keeps surface and landscape selections on a saved line', () => {
    const saved = hiking({ surface_tendency: 'paved', noise_penalty: 0.6 })
    expect(readProfileConfig(saved, 'hiking')).toEqual(saved)
    expect(sameProfile(saved, hiking(), defaults)).toBe(false)
  })

  it('leaves out a value that equals the default', () => {
    expect(withProfileValue(hiking({ uphill_cost: 9 }), 'uphill_cost', 7, defaults)).toEqual(hiking())
    expect(withProfileValue(hiking(), 'allow_steps', false, defaults)).toEqual(hiking({ allow_steps: false }))
  })

  it('keeps every set value while the defaults are missing', () => {
    expect(withProfileValue(hiking(), 'uphill_cost', 7, undefined)).toEqual(hiking({ uphill_cost: 7 }))
  })
})

it('retains individual known filters from newer profiles', () => {
  expect(
    readProfileConfig({ profile: 'mtb', modifier_filters: { is_electric: false, future: true, is_indoor: 1 } }, 'mtb'),
  ).toEqual({ profile: 'mtb', modifier_filters: { is_electric: false } })
})

describe('route duration', () => {
  const leg = {
    mode: 'routed' as const,
    distance_m: 1000,
    sub_segments: [
      {
        from_idx: 0,
        to_idx: 1,
        highway: 'track',
        surface: 'gravel',
        from_dist_m: 0,
        to_dist_m: 1000,
        walking_min_per_km: 12,
        ascent_m_per_km: 0,
      },
    ],
  }
  it('adds legs before rounding and scales the baseline by profile', () => {
    expect(estimatedRouteMinutes([leg, leg], 'hiking')).toBe(24)
    expect(estimatedRouteMinutes([leg, leg], 'mtb')).toBeLessThan(24)
  })
  it.each([
    ['mtb', 50, 130],
    ['trekking', 33, 137],
    ['gravel', 30, 104],
    ['road', 24, 84],
  ] as const)('estimates ten kilometres by %s on flats, climbs and descents', (profile, flat, uphill) => {
    const estimate = (ascent: number, walking: number) =>
      estimatedRouteMinutes(
        [
          {
            ...leg,
            distance_m: 10000,
            sub_segments: [
              { ...leg.sub_segments[0], to_dist_m: 10000, walking_min_per_km: walking, ascent_m_per_km: ascent },
            ],
          },
        ],
        profile,
      )
    expect(estimate(0, 12)).toBe(flat)
    expect(estimate(100, 16.9)).toBe(uphill)
    expect(estimate(0, 10)).toBe(flat)
  })
  it('leaves the crossing out of the time', () => {
    const [way] = leg.sub_segments
    const length = way.to_dist_m
    const ferry = { ...way, highway: 'ferry', walking_min_per_km: undefined, ascent_m_per_km: undefined }
    const withFerry = {
      ...leg,
      distance_m: leg.distance_m + 5000,
      sub_segments: [
        way,
        {
          ...ferry,
          from_idx: way.to_idx,
          to_idx: way.to_idx + 1,
          from_dist_m: length,
          to_dist_m: length + 5000,
        },
      ],
    }
    for (const profile of ['hiking', 'mtb']) {
      expect(estimatedRouteMinutes([withFerry], profile)).toBe(estimatedRouteMinutes([leg], profile))
      // A point at each pier leaves a leg that is only the crossing.
      expect(estimatedRouteMinutes([leg, { ...leg, sub_segments: [ferry] }], profile)).toBe(
        estimatedRouteMinutes([leg], profile),
      )
      expect(estimatedRouteMinutes([{ ...leg, sub_segments: [ferry] }], profile)).toBeUndefined()
    }
  })
  it('never shows a partial estimate', () => {
    expect(estimatedRouteMinutes([], 'hiking')).toBeUndefined()
    expect(
      estimatedRouteMinutes(
        [{ ...leg, sub_segments: [{ ...leg.sub_segments[0], ascent_m_per_km: undefined }] }],
        'road',
      ),
    ).toBeUndefined()
    const old = { ...leg.sub_segments[0], walking_min_per_km: undefined }
    expect(estimatedRouteMinutes([{ ...leg, sub_segments: [old] }], 'hiking')).toBeUndefined()
    const partial = { ...leg.sub_segments[0], from_idx: 1, to_idx: 2 }
    expect(estimatedRouteMinutes([{ ...leg, sub_segments: [partial] }], 'hiking')).toBeUndefined()
    expect(estimatedRouteMinutes([leg, { ...leg, sub_segments: [] }], 'hiking')).toBeUndefined()
    expect(estimatedRouteMinutes([{ ...leg, mode: 'offroad' }], 'hiking')).toBeUndefined()
  })
})
