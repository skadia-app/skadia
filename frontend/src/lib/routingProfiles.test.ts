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
