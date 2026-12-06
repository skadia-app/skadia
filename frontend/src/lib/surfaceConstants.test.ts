import { describe, it, expect } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  SURFACE_GROUP_KEYS,
  SURFACE_COLORS,
  aggregateSurfaces,
  highwayLabel,
  highwayLabels,
  surfaceGroupKey,
  surfaceGroupLabel,
  surfaceGroupLabels,
} from './surfaceConstants'

describe('SURFACE_GROUP_KEYS — mappings', () => {
  it('splits Schotter into fein/grob', () => {
    expect(SURFACE_GROUP_KEYS.compacted).toBe('fineGravel')
    expect(SURFACE_GROUP_KEYS.gravel).toBe('coarseGravel')
    expect(SURFACE_GROUP_KEYS.fine_gravel).toBe('coarseGravel')
    expect(SURFACE_GROUP_KEYS.pebblestone).toBe('coarseGravel')
  })
  it('maps new OSM keys', () => {
    expect(SURFACE_GROUP_KEYS.chipseal).toBe('asphalt')
    expect(SURFACE_GROUP_KEYS.brick).toBe('pavingStones')
    expect(SURFACE_GROUP_KEYS.stepping_stones).toBe('natural')
    expect(SURFACE_GROUP_KEYS.stone).toBe('rock')
    expect(SURFACE_GROUP_KEYS.decoturf).toBe('sportSurface')
    expect(SURFACE_GROUP_KEYS.carpet).toBe('sportSurface')
    expect(SURFACE_GROUP_KEYS.acrylic).toBe('sportSurface')
  })
})

describe('SURFACE_COLORS — new entries', () => {
  for (const key of ['fineGravel', 'coarseGravel', 'naturalFirm', 'naturalSoft', 'mixed']) {
    it(`has a color for '${key}'`, () => {
      expect(SURFACE_COLORS[key]).toMatch(/^#[0-9a-fA-F]{6}$/)
    })
  }
})

describe('aggregateSurfaces — back-compat', () => {
  it('aggregates a mixed surface list', () => {
    const result = aggregateSurfaces([
      { surface_type: 'asphalt', length_m: 1000 },
      { surface_type: 'asphalt', length_m: 1000 },
      { surface_type: 'gravel', length_m: 500 },
      { surface_type: 'fine_gravel', length_m: 500 },
    ])
    const asphalt = result.find(s => s.surface_type === 'asphalt')
    const schotter = result.find(s => s.surface_type === 'coarseGravel')
    expect(asphalt?.length_m).toBe(2000)
    expect(schotter?.length_m).toBe(1000)
  })
})

describe('labels follow the active language', () => {
  it('resolves group and highway labels on access', async () => {
    expect(surfaceGroupLabel('coarseGravel')).toBe('Schotter (grob)')
    expect(highwayLabel('cycleway')).toBe('Radweg')
    await i18n.changeLanguage('en')
    expect(surfaceGroupLabel('coarseGravel')).toBe(i18n.t('surfaceConstants.surfaces.coarseGravel'))
    expect(surfaceGroupLabel('coarseGravel')).not.toBe('Schotter (grob)')
    expect(surfaceGroupLabels().coarseGravel).toBe(surfaceGroupLabel('coarseGravel'))
    expect(highwayLabel('cycleway')).not.toBe('Radweg')
    expect(highwayLabels().cycleway).toBe(highwayLabel('cycleway'))
  })

  it('keeps colors stable across languages and falls back for unknown keys', async () => {
    const before = SURFACE_COLORS[surfaceGroupKey('gravel')]
    await i18n.changeLanguage('en')
    expect(SURFACE_COLORS[surfaceGroupKey('gravel')]).toBe(before)
    expect(surfaceGroupLabel('something_new')).toBe('something_new')
    expect(highwayLabel('something_new')).toBe('something_new')
  })
})
