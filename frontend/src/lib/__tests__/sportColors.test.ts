import { describe, expect, it } from 'vitest'
import { applySportColorPatch, groupColorPatch, resolveSportColor, type SportColors } from '../sportColors'
import { SPORT_DEFS, categoryForSport, sportColor } from '../sportTaxonomy'

describe('sport colors', () => {
  const of = (colors: SportColors, sport_type: string, sub_type?: string, fallback?: string) =>
    resolveSportColor(colors, { sport_type, sub_type }, fallback)

  it('uses the same taxonomy defaults in every view, even with a view-specific fallback', () => {
    for (const sport of SPORT_DEFS) {
      const expected = sport.color ?? categoryForSport(sport.sportType).color
      expect(sportColor(sport.sportType)).toBe(expected)
      expect(of({}, sport.sportType, undefined, '#123456')).toBe(expected)
    }
    expect(new Set(['running', 'walking', 'hiking'].map(sport => sportColor(sport))).size).toBe(3)
    expect(of({}, 'not_in_taxonomy', undefined, 'currentColor')).toBe('currentColor')
  })

  it('inherits a saved category even for sports absent from the saved palette', () => {
    const colors = { 'category:run': '#123456', hiking: '#ABCDEF' }
    expect(of(colors, 'running')).toBe('#123456')
    expect(of(colors, 'trail_running')).toBe('#123456')
    expect(of(colors, 'mountaineering')).toBe('#123456')
    expect(of(colors, 'hiking')).toBe('#ABCDEF')
    expect(of(colors, 'cycling')).toBe(sportColor('cycling'))
    expect(of({ 'category:other': '#111111' }, 'not_in_taxonomy', undefined, 'currentColor')).toBe('currentColor')
  })

  it('lets a subtype color win over its sport, and a sport over its category', () => {
    const colors = { 'category:bike': '#111111', cycling: '#222222', 'cycling:road': '#333333' }
    expect(of(colors, 'cycling', 'road')).toBe('#333333')
    expect(of(colors, 'cycling', 'mountain')).toBe('#222222')
    expect(of(colors, 'cycling', 'generic')).toBe('#222222')
    expect(of(colors, 'cycling')).toBe('#222222')
    expect(of({ 'category:run': '#111111', 'running:trail': '#444444' }, 'running')).toBe('#111111')
    // A legacy name stands for its sport and subtype.
    expect(of({ 'cycling:mountain': '#555555' }, 'mountain_biking')).toBe('#555555')
  })

  it('writes a group color to its sports and lets shown subtype colors give way', () => {
    const keys = ['cycling', 'cycling:road', 'running:trail']
    expect(groupColorPatch(keys, '#AABBCC')).toEqual({
      cycling: '#AABBCC',
      'cycling:road': null,
      'running:trail': '#AABBCC',
    })
    expect(groupColorPatch(keys, '#AABBCC', 'bike')).toEqual({
      'category:bike': '#AABBCC',
      cycling: null,
      running: null,
      'cycling:road': null,
      'running:trail': null,
    })
    const saved = { cycling: '#111111', 'cycling:road': '#222222', 'cycling:mountain': '#333333' }
    expect(applySportColorPatch(saved, { colors: groupColorPatch(['cycling', 'cycling:road'], null) })).toEqual({
      'cycling:mountain': '#333333',
    })
  })

  it('changes only the shown subtypes of a sport that is not shown as a whole', () => {
    expect(groupColorPatch(['cycling:road'], '#AABBCC')).toEqual({ 'cycling:road': '#AABBCC' })
    expect(groupColorPatch(['cycling:road'], null)).toEqual({ 'cycling:road': null })
    // Every offered entry of the sport is shown, so the sport takes the color.
    expect(groupColorPatch(['swimming:lap_swimming'], '#AABBCC', undefined, ['swimming'])).toEqual({
      swimming: '#AABBCC',
      'swimming:lap_swimming': null,
    })
  })

  it('uses the base sport for legacy aliases with or without a personal color', () => {
    expect(of({}, 'mountain_biking')).toBe(sportColor('cycling'))
    expect(of({}, 'open_water_swimming')).toBe(sportColor('swimming'))
    expect(of({ running: '#123456' }, 'trail_running')).toBe('#123456')
  })
})
