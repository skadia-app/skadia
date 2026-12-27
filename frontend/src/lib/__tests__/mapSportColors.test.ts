import {
  Color,
  createPropertyExpression,
  latest,
  type StylePropertySpecification,
} from '@maplibre/maplibre-gl-style-spec'
import { describe, expect, it } from 'vitest'
import { buildMapLineColor } from '../mapSportColors'
import { sportColor } from '../sportTaxonomy'

describe('mapSportColors', () => {
  const config = { mode: 'per-type' as const, uniformColor: '#ABCDEF', colors: { cycling: '#654321' } }

  it('uses the running color for generic, known and missing subtypes on track tiles', () => {
    const colors = { running: '#2040FF', cycling: '#FF8000' }
    const spec = latest.paint_line['line-color'] as StylePropertySpecification
    const paint = createPropertyExpression(buildMapLineColor(config, colors), 'line-color', spec)
    if (paint.result !== 'success') throw new Error(JSON.stringify(paint.value))
    const line = (properties: Record<string, string>) => {
      return paint.value.evaluate({ zoom: 15 }, { type: 'LineString', properties })
    }
    for (const sub_type of ['generic', 'trail', 'unknown']) {
      expect(line({ sport_type: 'running', sub_type })).toEqual(Color.parse(colors.running))
    }
    expect(line({ sport_type: 'running' })).toEqual(Color.parse(colors.running))
    expect(line({ sport_type: 'cycling' })).toEqual(Color.parse(colors.cycling))
    expect(line({ sport_type: 'not_in_taxonomy' })).toEqual(Color.parse(config.uniformColor))
  })

  it('colors a subtype with its own color and leaves its siblings to the sport', () => {
    const colors = { cycling: '#FF8000', 'cycling:road': '#2040FF', 'category:run': '#111111' }
    const spec = latest.paint_line['line-color'] as StylePropertySpecification
    const paint = createPropertyExpression(buildMapLineColor(config, colors), 'line-color', spec)
    if (paint.result !== 'success') throw new Error(JSON.stringify(paint.value))
    const line = (properties: Record<string, string>) =>
      paint.value.evaluate({ zoom: 15 }, { type: 'LineString', properties })
    expect(line({ sport_type: 'cycling', sub_type: 'road' })).toEqual(Color.parse('#2040FF'))
    expect(line({ sport_type: 'cycling', sub_type: 'mountain' })).toEqual(Color.parse('#FF8000'))
    expect(line({ sport_type: 'cycling' })).toEqual(Color.parse('#FF8000'))
    expect(line({ sport_type: 'running', sub_type: 'road' })).toEqual(Color.parse('#111111'))
  })

  it('colors subtypes without a color of their own by their sport and never falls back to browser overrides after reset', () => {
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
