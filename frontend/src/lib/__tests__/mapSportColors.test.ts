import { describe, expect, it } from 'vitest'
import { buildMapLineColor } from '../mapSportColors'
import { sportColor } from '../sportTaxonomy'

describe('mapSportColors', () => {
  const config = { mode: 'per-type' as const, uniformColor: '#ABCDEF', colors: { cycling: '#654321' } }

  it('colors every subtype by the base sport and never falls back to browser overrides after reset', () => {
    const expression = [...buildMapLineColor(config, { cycling: '#123456' })]
    expect(expression[1]).toEqual(['get', 'sport_type'])
    expect(expression[expression.indexOf('cycling') + 1]).toBe('#123456')
    const reset = [...buildMapLineColor(config, {})]
    expect(reset[reset.indexOf('cycling') + 1]).toBe(sportColor('cycling'))
    expect(reset).not.toContain('#654321')
  })

  it('keeps uniform mode independent from per-sport colors', () => {
    expect(buildMapLineColor({ ...config, mode: 'uniform' }, { cycling: '#123456' })).toBe('#ABCDEF')
  })
})
