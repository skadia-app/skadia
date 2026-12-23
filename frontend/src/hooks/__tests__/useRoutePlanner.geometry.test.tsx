import { describe, it, expect } from 'vitest'
import { buildCombinedProfileFromSegments, makeProfileSeg, makeWpList } from './useRoutePlanner.test-support'

describe('buildCombinedProfileFromSegments', () => {
  it('concatenates with junction-dedup', () => {
    // Seg1: [0..100], Seg2: [0..100]. Junction-dedup drops seg2's point at dist_m=0.
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ]),
      makeProfileSeg('w2', 'w3', 100, [
        { dist_m: 0, ele_m: 110 }, // junction — deduped
        { dist_m: 100, ele_m: 120 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2', 'w3')
    const out = buildCombinedProfileFromSegments(segs, wps)
    expect(out).not.toBeNull()
    // Output: 3 points (seg1[0], seg1[1], seg2[1])
    expect(out).toEqual([
      { dist_m: 0, ele_m: 100 },
      { dist_m: 100, ele_m: 110 },
      { dist_m: 200, ele_m: 120 },
    ])
  })

  it('preserves distAccum for empty-profile segments (M5 case)', () => {
    // Seg1: profile [0..100], seg2: NO profile (distance_m=200), seg3: [0..100]
    // seg3 must end at dist=400 (100 from seg1 + 200 gap fallback + 100 from seg3).
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ]),
      makeProfileSeg('w2', 'w3', 200, []), // M5: DEM gap — empty profile
      makeProfileSeg('w3', 'w4', 100, [
        { dist_m: 0, ele_m: 130 },
        { dist_m: 100, ele_m: 140 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2', 'w3', 'w4')
    const out = buildCombinedProfileFromSegments(segs, wps)
    // The gap has a point without elevation, so the chart does not connect both sides.
    expect(out).toEqual([
      { dist_m: 0, ele_m: 100 },
      { dist_m: 100, ele_m: 110 },
      { dist_m: 200, ele_m: null },
      { dist_m: 300, ele_m: 130 },
      { dist_m: 400, ele_m: 140 },
    ])
  })

  it('handles null ele_m points in DEM coverage gaps', () => {
    // ele_m may be null for DEM coverage gaps; they must be passed through.
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: null },
        { dist_m: 50, ele_m: null },
        { dist_m: 100, ele_m: 100 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2')
    const out = buildCombinedProfileFromSegments(segs, wps)
    expect(out).not.toBeNull()
    expect(out).toHaveLength(3)
    expect(out![0].ele_m).toBeNull()
    expect(out![1].ele_m).toBeNull()
    expect(out![2].ele_m).toBe(100)
  })

  it('returns null when no segment has a profile', () => {
    const segs = [makeProfileSeg('w1', 'w2', 100)]
    const wps = makeWpList('w1', 'w2')
    expect(buildCombinedProfileFromSegments(segs, wps)).toBeNull()
  })
})
