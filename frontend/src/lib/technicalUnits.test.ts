import type { TFunction } from 'i18next'
import { describe, expect, it } from 'vitest'
import { gearSchema } from './generatedGearSchema'
import { convertUnit, technicalNumber, unitLabel, weightGrams, weightNumber, weightText } from './technicalUnits'

describe('technical units', () => {
  it.each([
    [25.4, 'mm', 'in', 1],
    [100, 'psi', 'bar', 6.89475729317],
    [450, 'lb_per_in', 'n_per_mm', 78.8070758609],
    [0.12, 'l', 'ml', 120],
  ])('converts %s %s to %s', (value, from, to, expected) => {
    expect(convertUnit(value, from, to)).toBeCloseTo(expected, 9)
  })

  it('returns the entered number after converting back', () => {
    for (const [from, to] of [
      ['mm', 'in'],
      ['in', 'mm'],
      ['psi', 'bar'],
      ['bar', 'psi'],
      ['lb_per_in', 'n_per_mm'],
      ['n_per_mm', 'lb_per_in'],
      ['ml', 'l'],
    ])
      for (const value of [0, 0.1, 1.85, 2.35, -6.5, 27.2, 140, 203, 1234.56])
        expect(convertUnit(convertUnit(value, from, to)!, to, from), `${value} ${from}`).toBe(value)
  })

  it('does not convert between different kinds', () => {
    expect(convertUnit(10, 'mm', 'deg')).toBeNull()
    expect(convertUnit(10, 'clicks', 'turns')).toBeNull()
  })

  it('shortens converted fractions but keeps entered numbers', () => {
    expect(technicalNumber(convertUnit(140, 'mm', 'in')!, 'de')).toBe('5,512')
    expect(technicalNumber(convertUnit(65, 'psi', 'bar')!, 'en')).toBe('4.482')
    expect(technicalNumber(2.3456, 'de')).toBe('2,3456')
    expect(technicalNumber(1234.5, 'de', false)).toBe('1234,5')
  })

  it('keeps every gram of a weight shown in pounds', () => {
    expect(weightText(1240, 'metric', 'de')).toBe('1.240 g')
    expect(weightText(1240, 'imperial', 'de')).toBe('2,7337 lb')
    for (const grams of [0, 1, 280, 13_507, 2_147_483_647])
      expect(weightGrams(weightNumber(grams, 'imperial'), 'imperial')).toBe(grams)
    expect(weightGrams(2_147_483_648, 'metric')).toBeUndefined()
  })

  it('has no technical key as the label of any unit', () => {
    const t = ((key: string) => key) as unknown as TFunction
    for (const group of gearSchema.unitGroups ?? [])
      for (const unit of group.allowedUnits) expect(unitLabel(unit, t)).not.toMatch(/_per_|^deg$/)
  })
})
