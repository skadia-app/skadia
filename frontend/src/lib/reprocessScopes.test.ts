import { describe, expect, it } from 'vitest'
import {
  DEFAULT_SCOPES,
  GEO_SCOPE_KEYS,
  ALL_REPROCESS_SCOPE_KEYS,
  REPROCESS_SCOPE_KEYS,
  VALUE_CHECK_SCOPE,
  WORKSHOP_SCOPE_KEYS,
  availableReprocessScopeKeys,
  toBackendScope,
} from './reprocessScopes'

describe('reprocess scope catalog', () => {
  it('selects the recorder and sensors by default and lets either run independently', () => {
    expect(DEFAULT_SCOPES).toEqual(expect.arrayContaining(['devices', 'sensors']))
    expect(toBackendScope(new Set(['devices']))).toEqual(['devices'])
    expect(toBackendScope(new Set(['sensors']))).toEqual(['sensors'])
  })

  it('exposes stream-based analysis modules as selectable reprocess scopes', () => {
    expect(REPROCESS_SCOPE_KEYS).toContain('ascents')
    expect(REPROCESS_SCOPE_KEYS).toContain('intervals')
  })

  it('keeps stops out of geo scopes and splits settlements from borders', () => {
    expect(GEO_SCOPE_KEYS).not.toContain('stops')
    expect(GEO_SCOPE_KEYS).toContain('settlements')
    expect(GEO_SCOPE_KEYS).toContain('borders')
  })

  it('does not show route embeddings until the backend has an active implementation', () => {
    const allKeys = [...REPROCESS_SCOPE_KEYS, ...GEO_SCOPE_KEYS]

    expect(allKeys).not.toContain('embeddings')
  })

  it('serializes selected analysis scopes directly for the backend', () => {
    const selected = new Set(['ascents', 'stops', 'intervals', 'settlements'])

    expect(toBackendScope(selected)).toEqual(['ascents', 'stops', 'intervals', 'settlements'])
  })

  it('exposes auto title recompute as a default metadata scope', () => {
    const keys = REPROCESS_SCOPE_KEYS

    expect(keys).toContain('auto_title')
    expect(DEFAULT_SCOPES).toContain('auto_title')
    expect(toBackendScope(new Set(['auto_title']))).toEqual(['auto_title'])
  })

  it('maps all scopes to the core-safe subset when full-only capabilities are unavailable', () => {
    const keys = availableReprocessScopeKeys({
      features: {
        geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
        surface_enrichment: { configured: false, available: false, reason: 'core_profile' },
        osm_lift_snap: { configured: false, available: false, reason: 'core_profile' },
      },
    })

    expect(keys).toContain('streams')
    expect(keys).toContain('auto_title')
    expect(keys).toContain('ascents')
    expect(keys).toContain('intervals')
    expect(keys).toContain('lifts')
    expect(keys).not.toContain('summits')
    expect(keys).not.toContain('stops')
    expect(keys).not.toContain('surfaces')
  })

  it('keeps the Workshop-only value check scope out of the reprocess scopes', () => {
    expect(VALUE_CHECK_SCOPE).toBe('value_check')
    expect(WORKSHOP_SCOPE_KEYS).toEqual([VALUE_CHECK_SCOPE])
    expect(REPROCESS_SCOPE_KEYS).not.toContain(VALUE_CHECK_SCOPE)
    expect(ALL_REPROCESS_SCOPE_KEYS).not.toContain(VALUE_CHECK_SCOPE)
    expect(toBackendScope(new Set(['streams', VALUE_CHECK_SCOPE]), ALL_REPROCESS_SCOPE_KEYS)).toEqual(['streams'])
  })
})
