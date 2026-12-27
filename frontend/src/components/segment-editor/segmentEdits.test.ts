import { describe, expect, it } from 'vitest'
import type { UpdateSegmentPayload } from '@/api/segments'
import { describeManualChanges, mergeSegmentEdits, sameSportPredicates } from './segmentEdits'
import { buildExistingSegmentSportPatch } from './segmentSave'

const cycling = { sport: 'cycling' }
const running = { sport: 'running' }
const stored = {
  segment_type: 'trail',
  bidirectional: true,
  allowed_predicates: [cycling, running],
  segment_type_meta: { surface: 'Schotter', mtb_scale: '2', sac_scale: '', note: 'a' },
}
const meta = { surface: 'Schotter (grob)', mtb_scale: '2' }

describe('manual segment changes', () => {
  const cases: [string, UpdateSegmentPayload, string[]][] = [
    ['unchanged', {}, []],
    ['surface', { segment_type_meta: { ...meta, surface: 'Asphalt' } }, ['surface way']],
    ['aliases and empty details', { segment_type_meta: { ...meta, sac_scale: null, difficulty_color: '' } }, []],
    ['other key', { segment_type_meta: { ...meta, note: 'b' } }, []],
    ['fill a detail', { segment_type_meta: { ...meta, difficulty_color: 'rot' } }, ['difficulty_color way']],
    ['empty a detail', { segment_type_meta: { surface: meta.surface } }, ['mtb_scale way']],
    ['sports order', { allowed_predicates: [running, cycling] }, []],
    ['sports', { allowed_predicates: [cycling] }, ['allowed_predicates rules']],
    ['unrestricted', { allowed_predicates: null }, ['allowed_predicates rules']],
    ['direction', { bidirectional: false }, ['bidirectional rules']],
    [
      'type drops details',
      { segment_type: 'wintersport', segment_type_meta: {} },
      ['segment_type rules', 'surface rules', 'mtb_scale rules'],
    ],
    [
      'direction and surface',
      { bidirectional: false, segment_type_meta: { ...meta, surface: 'Asphalt' } },
      ['bidirectional rules', 'surface way'],
    ],
    [
      'direction and new detail',
      { bidirectional: false, segment_type_meta: { ...meta, sac_scale: 'T2' } },
      ['bidirectional rules', 'sac_scale way'],
    ],
  ]
  it.each(cases)('%s', (_, patch, expected) => {
    expect(describeManualChanges(stored, patch).map(change => change.field + ' ' + change.concerns)).toEqual(expected)
  })

  it('distinguishes subtypes and empty lists and ignores duplicate keys', () => {
    expect(sameSportPredicates([cycling, cycling], [cycling])).toBe(true)
    expect(sameSportPredicates([cycling], [{ ...cycling, sub_type: 'gravel' }])).toBe(false)
    expect(sameSportPredicates(null, [])).toBe(false)
    expect(
      buildExistingSegmentSportPatch({
        segType: 'trail',
        initialSegType: 'trail',
        initialAllowedPredicates: [cycling, running],
        selection: ['running', 'cycling'],
        touched: true,
      }),
    ).toEqual({})
  })
})

describe('conflicting segment edits', () => {
  it('keeps only local differences when another editor fills a detail', () => {
    const next = { ...stored, segment_type_meta: { ...meta, mtb_scale: 'S3' } }
    const result = mergeSegmentEdits(stored, next, { segment_type_meta: { ...meta, surface: 'Asphalt' } }, true)
    expect(result.meta).toEqual({ surface: 'Asphalt', mtb_scale: 'S3' })
    expect(result.conflict).toMatchObject({ resetVersion: false, dropped: [] })
  })
  it('names only edited details that no longer fit and keeps compatible changes', () => {
    const next = { ...stored, segment_type: 'wintersport', segment_type_meta: {} }
    const result = mergeSegmentEdits(
      stored,
      next,
      { segment_type_meta: { ...meta, surface: 'Sand', difficulty_color: 'red' } },
      false,
    )
    expect(result.meta).toEqual({ difficulty_color: 'red' })
    expect(result.conflict.dropped).toEqual(['surface'])
  })
  it('compares instants independently of their offset and clears only a pending manual version', () => {
    const before = { ...stored, current_version_valid_from_at: '2026-10-14T22:00:00Z' }
    const same = { ...stored, current_version_valid_from_at: '2026-10-15T00:00:00+02:00' }
    const next = { ...stored, current_version_valid_from_at: '2026-10-16T00:00:00+02:00' }
    expect(mergeSegmentEdits(before, same, {}, true).conflict.resetVersion).toBe(false)
    expect(mergeSegmentEdits(before, next, {}, true).conflict.resetVersion).toBe(true)
    expect(mergeSegmentEdits(before, next, {}, false).conflict.resetVersion).toBe(false)
  })
})
