import { describe, expect, it } from 'vitest'
import {
  buildExistingSegmentSportPatch,
  buildNewSegmentSportPatch,
  changedFields,
  segmentAccessPatch,
  segmentMetaPatch,
} from './segmentSave'

describe('segment sport save helpers', () => {
  it('expands new water all selection to explicit predicates', () => {
    const patch = buildNewSegmentSportPatch('wassersport', null)
    expect(patch.allowed_predicates).toContainEqual({ sport: 'swimming' })
    expect(patch.allowed_predicates).toContainEqual({ sport: 'fishing' })
    expect(patch.allowed_predicates).not.toContainEqual({ sport: 'diving' })
    expect(patch.sport_group).toBe('generic')
  })

  it('preserves legacy null on unrelated existing segment edits', () => {
    expect(
      buildExistingSegmentSportPatch({
        segType: 'standard',
        initialSegType: 'standard',
        selection: null,
        initialAllowedPredicates: null,
        touched: false,
      }),
    ).toEqual({})
  })

  it('preserves explicit predicates on unrelated existing segment edits', () => {
    expect(
      buildExistingSegmentSportPatch({
        segType: 'standard',
        initialSegType: 'standard',
        selection: ['running'],
        initialAllowedPredicates: [{ sport: 'running' }],
        touched: false,
      }),
    ).toEqual({})
  })

  it('converts touched existing all selection to explicit predicates', () => {
    const patch = buildExistingSegmentSportPatch({
      segType: 'wintersport',
      initialSegType: 'wintersport',
      selection: null,
      initialAllowedPredicates: null,
      touched: true,
    })
    expect(patch.allowed_predicates).toContainEqual({ sport: 'snowshoeing' })
    expect(patch.allowed_predicates).not.toBeNull()
    expect(patch).not.toHaveProperty('sport_group')
  })

  it('keeps lift on current legacy behavior', () => {
    expect(buildNewSegmentSportPatch('lift', null)).toEqual({ allowed_predicates: null, sport_group: 'generic' })
  })

  it('treats segment type changes as eligibility changes', () => {
    const patch = buildExistingSegmentSportPatch({
      segType: 'wintersport',
      initialSegType: 'standard',
      selection: null,
      initialAllowedPredicates: null,
      touched: false,
    })
    expect(patch.allowed_predicates).toContainEqual({ sport: 'snowshoeing' })
  })
})

describe('changed segment fields', () => {
  it('keeps only fields with a new value', () => {
    expect(changedFields({ name: 'A', description: 'x' }, { name: 'A', description: '' })).toEqual({ description: '' })
  })

  it('clears the access scope when a segment is no longer shared', () => {
    const shared = { visibility: 'shared' as const, access_scope_id: 'scope-1' }
    expect(segmentAccessPatch(shared, 'shared', 'scope-1')).toEqual({})
    expect(segmentAccessPatch(shared, 'shared', 'scope-2')).toEqual({
      visibility: 'shared',
      access_scope_id: 'scope-2',
    })
    expect(segmentAccessPatch(shared, 'private', 'scope-1')).toEqual({ visibility: 'private', access_scope_id: null })
    expect(segmentAccessPatch({ visibility: 'public' }, 'public', null)).toEqual({})
  })

  it('drops details of another segment type and keeps unknown ones', () => {
    const none = { sac_scale: null, mtb_scale: null, surface: null, difficulty_color: null }
    const meta = { surface: 'gravel', difficulty_color: 'red', note: 'kept' }
    const edited = { ...none, surface: 'gravel', difficulty_color: 'red' }
    expect(segmentMetaPatch('trail', 'trail', meta, edited)).toEqual({})
    expect(segmentMetaPatch('wintersport', 'trail', meta, edited)).toEqual({
      segment_type_meta: { difficulty_color: 'red', note: 'kept' },
    })
    expect(segmentMetaPatch('trail', 'trail', { surface: 'gravel' }, none)).toEqual({ segment_type_meta: {} })
  })

  it.each(['standard', 'trail', 'lap'] as const)('keeps and changes the surface of a %s segment', segType => {
    const edited = { sac_scale: null, mtb_scale: null, surface: 'gravel', difficulty_color: null }
    expect(segmentMetaPatch(segType, segType, { surface: 'gravel' }, edited)).toEqual({})
    expect(segmentMetaPatch(segType, segType, {}, edited)).toEqual({ segment_type_meta: { surface: 'gravel' } })
  })

  it('leaves details alone that the unchanged type does not offer', () => {
    const edited = { sac_scale: 'T2', mtb_scale: null, surface: null, difficulty_color: null }
    expect(segmentMetaPatch('standard', 'standard', { sac_scale: 'T2' }, edited)).toEqual({})
  })
})
