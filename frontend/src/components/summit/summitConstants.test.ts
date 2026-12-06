import { describe, expect, it } from 'vitest'
import { isSameSummit, summitKind } from './summitConstants'

describe('summitKind', () => {
  it('maps the collection category and subtype to summit, pass or saddle', () => {
    expect(summitKind({ category: 'summit', subtype: 'peak' })).toBe('summit')
    expect(summitKind({ category: 'summit', subtype: 'volcano' })).toBe('summit')
    expect(summitKind({ category: 'pass', subtype: 'road' })).toBe('pass')
    expect(summitKind({ category: 'pass', subtype: null })).toBe('pass')
    expect(summitKind({ category: 'pass', subtype: 'saddle' })).toBe('saddle')
  })

  it('treats entries without a category as summits', () => {
    expect(summitKind({})).toBe('summit')
  })
})

describe('isSameSummit', () => {
  const node = { osm_type: 'N', osm_id: 42, name: 'Synthetic Peak' }

  it('matches by OSM type and id, not by name', () => {
    expect(isSameSummit(node, { osm_type: 'N', osm_id: 42, name: 'Renamed Peak' })).toBe(true)
    expect(isSameSummit(node, { osm_type: 'W', osm_id: 42, name: 'Synthetic Peak' })).toBe(false)
    expect(isSameSummit(node, { osm_type: 'N', osm_id: 43, name: 'Synthetic Peak' })).toBe(false)
  })

  it('falls back to the name without OSM ids and handles no selection', () => {
    expect(isSameSummit({ osm_id: null, name: 'Synthetic Peak' }, { osm_id: null, name: 'Synthetic Peak' })).toBe(true)
    expect(isSameSummit(null, node)).toBe(false)
  })
})
