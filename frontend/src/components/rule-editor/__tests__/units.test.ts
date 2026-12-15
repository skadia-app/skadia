import { describe, expect, it } from 'vitest'
import { findFieldDef } from '../catalog'
import { displayNumberValue, displayRangePart, storedNumberValue, storedRangePart, unitLabel } from '../units'

const imperial = { units: 'imperial', locale: 'en' } as const
const metric = { units: 'metric', locale: 'de' } as const

describe('rule thresholds', () => {
  it('converts elevation gain per distance in both numeric and range inputs', () => {
    const field = findFieldDef('elevation_gain_per_km')
    if (!field) throw new Error('missing field')
    expect(unitLabel(field.unit, metric)).toBe('m/km')
    expect(unitLabel(field.unit, imperial)).toBe('ft/mi')
    expect(displayNumberValue(field, 12.5, metric)).toBe(12.5)
    expect(displayNumberValue(field, 12.5, imperial)).toBe(66)
    expect(storedNumberValue(field, '66', imperial)).toBe(12.5)
    expect(displayRangePart(field, '25', imperial)).toBe('132')
    expect(storedRangePart(field, '132', imperial)).toBe('25')
  })

  it('stores the effective minimum in Celsius', () => {
    const field = findFieldDef('effective_min_temp_c')
    if (!field) throw new Error('missing field')
    expect(displayNumberValue(field, 0, imperial)).toBe(32)
    expect(storedNumberValue(field, '32', imperial)).toBe(0)
  })
})
