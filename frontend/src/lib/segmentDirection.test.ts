import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  activityEffortDirectionLabel,
  segmentDirectionLabel,
  segmentDirectionLabels,
  segmentHasDirection,
} from './segmentDirection'

describe('segmentDirection', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  const t = i18n.t.bind(i18n)

  it('derives labels from elevation profile, lift type, or generic course direction', () => {
    expect(segmentDirectionLabels({ segment_type: 'standard', climb_type: 'bergauf' }, t)).toEqual({
      forward: 'Bergauf',
      reverse: 'Bergab',
    })
    expect(segmentDirectionLabels({ segment_type: 'trail', climb_type: 'bergab' }, t)).toEqual({
      forward: 'Bergab',
      reverse: 'Bergauf',
    })
    expect(segmentDirectionLabels({ segment_type: 'lift', climb_type: 'bergfahrt' }, t)).toEqual({
      forward: 'Bergfahrt',
      reverse: 'Talfahrt',
    })
    expect(segmentDirectionLabels({ segment_type: 'standard', climb_type: 'standard' }, t)).toEqual({
      forward: 'Streckenrichtung',
      reverse: 'Gegenrichtung',
    })
    expect(segmentDirectionLabel({ segment_type: 'standard', climb_type: 'bergauf' }, true, t)).toBe('Bergab')
    expect(segmentDirectionLabel(undefined, false, t)).toBe('Streckenrichtung')
    expect(segmentDirectionLabel(undefined, true, t)).toBe('Gegenrichtung')
  })

  it('disables direction for lap courses and checkpoint courses', () => {
    expect(segmentHasDirection({ segment_type: 'standard', course_kind: 'line' })).toBe(true)
    expect(segmentHasDirection({ segment_type: 'lap', course_kind: 'line' })).toBe(false)
    expect(segmentHasDirection({ segment_type: 'standard', course_kind: 'checkpoint_sequence' })).toBe(false)
  })

  it('uses generic direction labels on activities and omits direction for laps and checkpoint courses', () => {
    expect(activityEffortDirectionLabel({ segment_type: 'standard', course_kind: 'line', is_reverse: false }, t)).toBe(
      'Streckenrichtung',
    )
    expect(activityEffortDirectionLabel({ segment_type: 'trail', course_kind: 'line', is_reverse: true }, t)).toBe(
      'Gegenrichtung',
    )
    expect(activityEffortDirectionLabel({ segment_type: 'lap', course_kind: 'line', is_reverse: false }, t)).toBeNull()
    expect(
      activityEffortDirectionLabel(
        { segment_type: 'standard', course_kind: 'checkpoint_sequence', is_reverse: false },
        t,
      ),
    ).toBeNull()
  })
})
