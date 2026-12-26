import { describe, expect, it } from 'vitest'
import { resolveSportColor } from '../sportColors'
import { SPORT_DEFS, categoryForSport, sportColor } from '../sportTaxonomy'

describe('sport colors', () => {
  it('uses the same taxonomy defaults in every view, even with a view-specific fallback', () => {
    for (const sport of SPORT_DEFS) {
      const expected = sport.color ?? categoryForSport(sport.sportType).color
      expect(sportColor(sport.sportType)).toBe(expected)
      expect(resolveSportColor({}, sport.sportType, '#123456')).toBe(expected)
    }
    expect(new Set(['running', 'walking', 'hiking'].map(sport => sportColor(sport))).size).toBe(3)
    expect(resolveSportColor({}, 'not_in_taxonomy', 'currentColor')).toBe('currentColor')
  })

  it('inherits a saved category even for sports absent from the saved palette', () => {
    const colors = { 'category:run': '#123456', hiking: '#ABCDEF' }
    expect(resolveSportColor(colors, 'running')).toBe('#123456')
    expect(resolveSportColor(colors, 'trail_running')).toBe('#123456')
    expect(resolveSportColor(colors, 'mountaineering')).toBe('#123456')
    expect(resolveSportColor(colors, 'hiking')).toBe('#ABCDEF')
    expect(resolveSportColor(colors, 'cycling')).toBe(sportColor('cycling'))
    expect(resolveSportColor({ 'category:other': '#111111' }, 'not_in_taxonomy', 'currentColor')).toBe('currentColor')
  })

  it('uses the base sport for legacy aliases with or without a personal color', () => {
    expect(resolveSportColor({}, 'mountain_biking')).toBe(sportColor('cycling'))
    expect(resolveSportColor({}, 'open_water_swimming')).toBe(sportColor('swimming'))
    expect(resolveSportColor({ running: '#123456' }, 'trail_running')).toBe('#123456')
  })
})
