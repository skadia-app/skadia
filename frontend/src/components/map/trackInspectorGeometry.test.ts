import { describe, expect, it } from 'vitest'
import {
  clampPopoverPosition,
  computeInitialPopoverPosition,
  computePreviewSide,
  extractUniqueHitActivityIds,
  isClickWithinDragThreshold,
  type FeatureLike,
} from './trackInspectorGeometry'

describe('extractUniqueHitActivityIds', () => {
  it('deduplicates by activity_id, keeps newest activity_date, and sorts descending', () => {
    const features: FeatureLike[] = [
      { properties: { activity_id: 'a2', activity_date: '2026-04-01' } },
      { properties: { activity_id: 'a1', activity_date: '2026-03-10' } },
      { properties: { activity_id: 'a2', activity_date: '2026-05-15' } },
      { properties: { activity_id: 'a3', activity_date: '2026-06-01' } },
      { properties: { activity_id: '  ' } },
      { properties: {} },
      { properties: null },
    ]

    const result = extractUniqueHitActivityIds(features)
    expect(result).toEqual({
      ids: ['a3', 'a2', 'a1'],
      totalUniqueCount: 3,
      truncated: false,
    })
  })

  it('caps at maxIds and sets truncated=true when unique hits exceed cap', () => {
    const features: FeatureLike[] = Array.from({ length: 505 }, (_, i) => {
      const day = String((i % 28) + 1).padStart(2, '0')
      const month = String((Math.floor(i / 28) % 12) + 1).padStart(2, '0')
      return {
        properties: {
          activity_id: `id-${String(i).padStart(3, '0')}`,
          activity_date: `2026-${month}-${day}`,
        },
      }
    })

    const result = extractUniqueHitActivityIds(features, 500)
    expect(result.ids).toHaveLength(500)
    expect(result.totalUniqueCount).toBe(505)
    expect(result.truncated).toBe(true)
  })
})

describe('computeInitialPopoverPosition', () => {
  const container = { width: 1000, height: 700 }
  const panel = { width: 300, height: 320 }
  const insets = { top: 64, right: 16, bottom: 56, left: 16 }

  it('opens below-right of anchor when there is plenty of space', () => {
    expect(computeInitialPopoverPosition({ x: 200, y: 200 }, container, panel, insets)).toEqual({
      x: 212,
      y: 212,
    })
  })

  it('flips left and up near bottom-right edges and respects safe insets', () => {
    expect(computeInitialPopoverPosition({ x: 960, y: 660 }, container, panel, insets)).toEqual({
      x: 648,
      y: 324,
    })
  })

  it('clamps near top-left edge respecting top and left safe insets', () => {
    expect(computeInitialPopoverPosition({ x: 2, y: 10 }, container, panel, insets)).toEqual({
      x: 16,
      y: 64,
    })
  })

  it('clamps cleanly even when container is smaller than panel', () => {
    expect(
      computeInitialPopoverPosition(
        { x: 100, y: 100 },
        { width: 280, height: 240 },
        panel,
        insets,
      ),
    ).toEqual({
      x: 16,
      y: 64,
    })
  })
})

describe('computePreviewSide', () => {
  it('defaults to right when enough room exists', () => {
    expect(computePreviewSide(100, 280, 296, 1000, 8, 12)).toBe('right')
  })

  it('flips to left when right overflows and left fits', () => {
    expect(computePreviewSide(500, 280, 296, 1000, 8, 12)).toBe('left')
  })

  it('picks side with more space when both sides overflow in narrow container', () => {
    expect(computePreviewSide(250, 280, 296, 600, 8, 12)).toBe('left')
    expect(computePreviewSide(30, 280, 296, 600, 8, 12)).toBe('right')
  })
})

describe('clampPopoverPosition', () => {
  it('clamps dragged coordinates inside all 4 borders', () => {
    const container = { width: 800, height: 600 }
    const panel = { width: 300, height: 250 }

    expect(clampPopoverPosition({ x: -50, y: -20 }, container, panel, 12)).toEqual({ x: 12, y: 12 })
    expect(clampPopoverPosition({ x: 750, y: 580 }, container, panel, 12)).toEqual({
      x: 488,
      y: 338,
    })
    expect(clampPopoverPosition({ x: 200, y: 150 }, container, panel, 12)).toEqual({
      x: 200,
      y: 150,
    })
  })
})

describe('isClickWithinDragThreshold', () => {
  it('returns false when downPoint or upPoint is missing', () => {
    expect(isClickWithinDragThreshold(null, { x: 10, y: 10 })).toBe(false)
    expect(isClickWithinDragThreshold({ x: 10, y: 10 }, null)).toBe(false)
  })

  it('accepts movement within threshold (<= 5px) and rejects drags beyond threshold', () => {
    expect(isClickWithinDragThreshold({ x: 100, y: 100 }, { x: 100, y: 100 }, 5)).toBe(true)
    expect(isClickWithinDragThreshold({ x: 100, y: 100 }, { x: 103, y: 104 }, 5)).toBe(true) // dist = 5
    expect(isClickWithinDragThreshold({ x: 100, y: 100 }, { x: 104, y: 104 }, 5)).toBe(false) // dist ~5.66
  })
})
