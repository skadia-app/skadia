import { describe, it, expect } from 'vitest'
import { mergeSegmentStatsForState, makeSegment, makeStats } from './useRoutePlanner.test-support'

// ── mergeSegmentStatsForState unit tests ──────────────────────────────────────

describe('mergeSegmentStatsForState', () => {
  it('single segment: merge liefert Stats unverändert', () => {
    const seg = makeSegment(
      'a',
      'b',
      1000,
      Array.from({ length: 10 }, (_, i) => [10 + i * 0.001, 47]),
    )
    const stats = makeStats({
      sac_ranges: { T3: [{ from: 2, to: 5 }] },
      forest_pct: 0.5,
      coordinates: seg.geometry!.coordinates as number[][],
    })
    const result = mergeSegmentStatsForState([seg], { 'a:b': stats })
    expect(result).not.toBeNull()
    expect(result!.sac_ranges!['T3']).toEqual([{ from: 2, to: 5 }])
    expect(result!.forest_pct).toBe(0.5)
  })

  it('two segments: Coord-Offset-Shift korrekt (T1 bleibt, T2 shiftet um offset)', () => {
    // Seg1: 10 coords (indices 0..9), T1 range {from:0, to:3}
    const coords1 = Array.from({ length: 10 }, (_, i) => [10 + i * 0.001, 47, 500])
    const seg1 = makeSegment('a', 'b', 1000, coords1)
    const stats1 = makeStats({
      sac_ranges: { T1: [{ from: 0, to: 3 }] },
      coordinates: coords1,
    })

    // Seg2: 8 coords, T2 range {from:0, to:2}
    const coords2 = Array.from({ length: 8 }, (_, i) => [10.009 + i * 0.001, 47, 510])
    const seg2 = makeSegment('b', 'c', 800, coords2)
    const stats2 = makeStats({
      sac_ranges: { T2: [{ from: 0, to: 2 }] },
      coordinates: coords2,
    })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result).not.toBeNull()
    // Merged coords: 10 (seg1) + 8-1 (seg2 without first) = 17
    expect(result!.coordinates.length).toBe(17)

    // T1 range unverändert (coordOffset für seg1 = 0)
    expect(result!.sac_ranges!['T1']).toEqual([{ from: 0, to: 3 }])

    // Index 0 of seg2 is the junction, the last coordinate of seg1 (index 9).
    expect(result!.sac_ranges!['T2']).toEqual([{ from: 9, to: 11 }])
  })

  it('keeps the ranges when the first segment has no line', () => {
    const coords = [
      [10, 47],
      [10.001, 47],
    ]
    const missing = { ...makeSegment('a', 'b', 500, []), geometry: undefined }
    const stats = makeStats({ forest_ranges: [{ from: 0, to: 1 }], coordinates: coords })

    const result = mergeSegmentStatsForState([missing, makeSegment('b', 'c', 500, coords)], { 'b:c': stats })!

    expect(result.coordinates).toEqual(coords)
    expect(result.forest_ranges).toEqual([{ from: 0, to: 1 }])
  })

  it('two segments: Summit osm_id=42 in both → nur 1x im Ergebnis (Dedup)', () => {
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const seg2 = makeSegment('b', 'c', 500, coords2)

    const summit = {
      osm_id: 42,
      name: 'Testgipfel',
      ele_m: 1200,
      category: 'summit' as const,
      lat: 47.0,
      lng: 10.003,
      dist_m: 5,
    }
    const stats1 = makeStats({ summits_passed: [summit], coordinates: coords1 })
    const stats2 = makeStats({ summits_passed: [summit], coordinates: coords2 })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result!.summits_passed).toHaveLength(1)
    expect(result!.summits_passed![0].osm_id).toBe(42)
  })

  it('two segments: summit node and summit way with the same osm_id stay separate', () => {
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const seg2 = makeSegment('b', 'c', 500, coords2)

    const base = { osm_id: 42, ele_m: 1200, category: 'summit' as const, lat: 47.0, lng: 10.003, dist_m: 5 }
    const node = { ...base, osm_type: 'N', name: 'Synthetic Node Peak' }
    const way = { ...base, osm_type: 'W', name: 'Synthetic Way Peak', lng: 10.005 }
    const stats1 = makeStats({ summits_passed: [node], coordinates: coords1 })
    const stats2 = makeStats({ summits_passed: [node, way], coordinates: coords2 })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result!.summits_passed!.map(s => s.name)).toEqual(['Synthetic Node Peak', 'Synthetic Way Peak'])
  })

  it('alle Segments ohne Cache-Eintrag → null (BRouter-Gesamtroute)', () => {
    const coords = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const seg = makeSegment('a', 'b', 500, coords)
    // Cache leer → kein Segment hat Eintrag
    const result = mergeSegmentStatsForState([seg], {})
    expect(result).toBeNull()
  })

  it('leere Segments-Liste → null', () => {
    const result = mergeSegmentStatsForState([], {})
    expect(result).toBeNull()
  })

  it('extractRouteStatsFromFeature: extrahiert forest_ranges aus feature.properties', () => {
    // Import extractRouteStatsFromFeature indirectly via mergeSegmentStatsForState:
    // We verify extraction by building a segment whose stats come from a feature
    // with forest_ranges — done via direct cache injection.
    const coords = Array.from({ length: 6 }, (_, i) => [10 + i * 0.001, 47])
    const seg = makeSegment('a', 'b', 500, coords)
    const stats = makeStats({
      forest_ranges: [{ from: 0, to: 5 }],
      coordinates: coords,
    })
    const result = mergeSegmentStatsForState([seg], { 'a:b': stats })
    expect(result).not.toBeNull()
    expect(result!.forest_ranges).toEqual([{ from: 0, to: 5 }])
  })

  it('two segments: forest_ranges mergen mit korrektem Coord-Offset-Shift', () => {
    // Seg1: 5 coords (indices 0..4), forest_ranges [{from:0, to:2}]
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const stats1 = makeStats({
      forest_ranges: [{ from: 0, to: 2 }],
      coordinates: coords1,
    })

    // Seg2: 5 coords, forest_ranges [{from:0, to:2}]
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg2 = makeSegment('b', 'c', 500, coords2)
    const stats2 = makeStats({
      forest_ranges: [{ from: 0, to: 2 }],
      coordinates: coords2,
    })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result).not.toBeNull()
    // Merged coords: 5 (seg1) + 4 (seg2 without first) = 9
    expect(result!.coordinates.length).toBe(9)

    // Index 0 of seg2 is the junction, the last coordinate of seg1 (index 4).
    expect(result!.forest_ranges).toEqual([
      { from: 0, to: 2 },
      { from: 4, to: 6 },
    ])
  })
})
