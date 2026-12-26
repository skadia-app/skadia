import { describe, expect, it } from 'vitest'
import { GENERATED_RECORD_MATCH_RULES } from '../generatedRecordProjections'
import { MAIN_CATEGORIES, POWER_CURVE_GROUPS } from '../recordsConstants'
import { resolveSportColor } from '../sportColors'
import { segmentGroupColor, singleSportColor } from '../sportGroupColors'
import { sportsInCategory } from '../sportTaxonomy'

const colors = {
  cycling: '#001122',
  swimming: '#334455',
  running: '#667788',
  hiking: '#99AABB',
  rock_climbing: '#CCDDEE',
  multisport: '#112233',
}
const getSportColor = (sport: string, fallback?: string) => resolveSportColor(colors, sport, fallback)

describe('single-sport group colors', () => {
  it('resolves multiple matching rules for one sport but keeps the mixed hiking category independent', () => {
    const recordColor = (groups: string[]) =>
      singleSportColor(
        GENERATED_RECORD_MATCH_RULES.filter(rule => groups.includes(rule.recordGroup)),
        getSportColor,
        '#abcdef',
      )
    expect(recordColor(MAIN_CATEGORIES.laufen)).toBe(colors.running)
    expect(recordColor(MAIN_CATEGORIES.radfahren)).toBe(colors.cycling)
    expect(recordColor(MAIN_CATEGORIES.schwimmen)).toBe(colors.swimming)
    expect(recordColor(MAIN_CATEGORIES.wandern)).toBe('#abcdef')
    expect(recordColor(POWER_CURVE_GROUPS.laufen!)).toBe(colors.running)
    expect(recordColor(POWER_CURVE_GROUPS.radfahren!)).toBe(colors.cycling)
  })

  it('uses the entire category, including sports hidden from manual selection', () => {
    const categoryColor = (key: string) => singleSportColor(sportsInCategory(key), getSportColor, '#abcdef')
    expect(categoryColor('bike')).toBe(colors.cycling)
    expect(categoryColor('climb')).toBe(colors.rock_climbing)
    for (const key of ['water', 'run', 'multi', 'unrecognized']) expect(categoryColor(key)).toBe('#abcdef')
  })

  it('keeps per-view defaults for mixed, unknown, and unconfigured segment groups', () => {
    expect(segmentGroupColor('bike', getSportColor, 'currentColor')).toBe(colors.cycling)
    expect(segmentGroupColor('swim', getSportColor, '#06B6D4')).toBe(colors.swimming)
    for (const key of ['foot', 'ski', 'paddle', 'generic', 'unrecognized']) {
      expect(segmentGroupColor(key, getSportColor, 'currentColor')).toBe('currentColor')
    }
    const unset = (sport: string, fallback?: string) => resolveSportColor({}, sport, fallback)
    expect(segmentGroupColor('bike', unset, 'currentColor')).toBe('currentColor')
    expect(segmentGroupColor('bike', unset, '#F97316')).toBe('#F97316')
  })
})
