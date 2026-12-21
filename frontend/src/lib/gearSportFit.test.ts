import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { GearDefaultSportPredicate } from '@/api/types'
import { gearSportFit, partitionGearBySport, sportGroupsGear } from './gearSportFit'

const cyclingShoes = { applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'gravel_cycling' }] }
const runningShoes = { applicable_sport_predicates: [{ sport_type: 'running' }] }
const skis = {
  applicable_sport_predicates: [{ sport_type: 'alpine_skiing' }, { sport_type: 'backcountry_skiing' }],
}
// Stored without predicates; the API derives the type defaults.
const storedEmptySkis = {
  applicable_sport_predicates: [],
  effective_sport_predicates: [{ sport_type: 'alpine_skiing' }, { sport_type: 'cross_country_skiing' }],
}
const storedEmptyRunningShoes = {
  applicable_sport_predicates: [],
  effective_sport_predicates: [{ sport_type: 'running' }],
}
const indoorBike = { applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'indoor_cycling' }] }
const unrestricted = { applicable_sport_predicates: [], effective_sport_predicates: [] }

// The backend chooses the primary gear of imported activities by the same rule.
const sharedCases: {
  name: string
  predicates: GearDefaultSportPredicate[]
  sport_type: string
  sub_type: string
  fit: string
  grouped: boolean
}[] = JSON.parse(readFileSync('../services/api/internal/gear/testdata/sport_fit.json', 'utf8'))

describe('sport fit shared with the backend', () => {
  it.each(sharedCases)('$name', ({ predicates, sport_type, sub_type, fit, grouped }) => {
    expect(gearSportFit({ applicable_sport_predicates: predicates }, sport_type, sub_type)).toBe(fit)
    expect(sportGroupsGear(sport_type, sub_type)).toBe(grouped)
  })
})

describe('gearSportFit', () => {
  it('matches on the sport type only, ignoring sub-types', () => {
    expect(gearSportFit(cyclingShoes, 'cycling', 'road')).toBe('matching')
    expect(gearSportFit(indoorBike, 'cycling', 'mountain')).toBe('matching')
  })

  it('puts gear for other sports in the other group', () => {
    expect(gearSportFit(runningShoes, 'cycling')).toBe('other')
    expect(gearSportFit(skis, 'cycling')).toBe('other')
  })

  it('uses the effective predicates for gear stored without any', () => {
    expect(gearSportFit(storedEmptySkis, 'cycling')).toBe('other')
    expect(gearSportFit(storedEmptySkis, 'alpine_skiing')).toBe('matching')
    expect(gearSportFit(storedEmptyRunningShoes, 'cycling')).toBe('other')
    expect(gearSportFit(storedEmptyRunningShoes, 'running')).toBe('matching')
  })

  it('reports gear without any sport as unrestricted, never as matching', () => {
    expect(gearSportFit(unrestricted, 'cycling')).toBe('unrestricted')
    expect(gearSportFit({ applicable_sport_predicates: [] }, 'cycling')).toBe('unrestricted')
  })

  it('lets gear for a specific skiing sport fit the broad skiing fallback', () => {
    expect(gearSportFit(skis, 'skiing')).toBe('matching')
    expect(gearSportFit(runningShoes, 'skiing')).toBe('other')
  })

  it('lets cycling gear fit indoor cycling on fitness equipment', () => {
    expect(gearSportFit(indoorBike, 'fitness_equipment', 'indoor_cycling')).toBe('matching')
    expect(gearSportFit(cyclingShoes, 'cycling', 'indoor_cycling')).toBe('matching')
    expect(gearSportFit(runningShoes, 'fitness_equipment', 'indoor_cycling')).toBe('other')
  })

  it('resolves legacy sport aliases', () => {
    expect(gearSportFit(indoorBike, 'indoor_cycling')).toBe('matching')
  })
})

describe('sportGroupsGear', () => {
  it('groups for single sports and broad fallbacks', () => {
    expect(sportGroupsGear('cycling')).toBe(true)
    expect(sportGroupsGear('skiing')).toBe(true)
  })

  it('does not group for multisport, transition, system or unknown sports', () => {
    expect(sportGroupsGear('multisport')).toBe(false)
    expect(sportGroupsGear('transition')).toBe(false)
    expect(sportGroupsGear('unknown')).toBe(false)
    expect(sportGroupsGear('generic')).toBe(false)
    expect(sportGroupsGear('definitely_not_a_sport')).toBe(false)
    expect(sportGroupsGear('')).toBe(false)
    expect(sportGroupsGear(undefined)).toBe(false)
  })
})

describe('partitionGearBySport', () => {
  it('splits gear into matching, unrestricted and other, keeping the input order', () => {
    const items = [
      { id: 'skis', ...storedEmptySkis },
      { id: 'cycling-shoes', ...cyclingShoes },
      { id: 'bottle', ...unrestricted },
      { id: 'running-shoes', ...storedEmptyRunningShoes },
    ]
    const groups = partitionGearBySport(items, 'cycling')
    expect(groups.matching.map(item => item.id)).toEqual(['cycling-shoes'])
    expect(groups.unrestricted.map(item => item.id)).toEqual(['bottle'])
    expect(groups.other.map(item => item.id)).toEqual(['skis', 'running-shoes'])
  })
})
