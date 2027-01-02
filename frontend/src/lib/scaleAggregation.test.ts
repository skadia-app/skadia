import { describe, expect, it } from 'vitest'
import type { RouteSubSegment } from '@/api/routes'
import { filterSubSegmentsByDescriptor } from './descriptorFilter'
import { aggregateScaleLevels } from './scaleAggregation'
import { MTB_BADGE_COLORS } from './scaleColors'

// A grade the lists do not know would disappear from the difficulty display.
describe('mountain bike grade S6', () => {
  it('is the hardest level of a route', () => {
    const coordinates = [
      [10, 47],
      [10.01, 47],
      [10.02, 47],
    ]
    const ranges = { S2: [{ from: 0, to: 1 }], S6: [{ from: 1, to: 2 }] }
    const { maxLevel, breakdown } = aggregateScaleLevels(ranges, coordinates, 'mtb')
    expect(maxLevel).toBe('S6')
    expect(breakdown.map(b => b.level)).toEqual(['S2', 'S6'])
    expect(MTB_BADGE_COLORS.S6).toBe(MTB_BADGE_COLORS.S5)
  })

  it('counts as technical', () => {
    const segments = [{ mtb_scale: 'S6' }, { mtb_scale: 'S1' }] as RouteSubSegment[]
    expect(filterSubSegmentsByDescriptor(segments, 'mtb_technical')).toEqual([segments[0]])
  })
})
