import { describe, expect, it } from 'vitest'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import { measureCourse, type CoursePoint } from './measuredCourse'
import {
  measuredRecording,
  passRange,
  preferredPass,
  recordedPoints,
  rideSection,
  sourceVisits,
  closestVisit,
  chooseVisit,
  extensionPiece,
  applyExtension,
  needsApproval,
  needsBridge,
  runsBack,
} from './rideCourse'
import { checkDraft } from './courseDraft'

describe('ride selection', () => {
  const at = (s: number) => new Date(s * 1000).toISOString()
  const pass = { started_at: at(2), ended_at: at(9), reversed: false, distance_m: 220 }
  const back = { ...pass, reversed: true }
  it('prefers the last forward pass and otherwise the last return', () => {
    expect(preferredPass([back, { ...pass }, pass, back])).toBe(pass)
    expect(preferredPass([{ ...back }, back])).toBe(back)
  })
  it('takes the closest remaining times, preserving all samples across the date line', () => {
    const points = recordedPoints([
      { time: at(0), lng: 178, lat: 1 },
      { time: at(1), lng: 179.999, lat: 1 },
      { time: at(2), lng: null, lat: 1 },
      { time: at(6), lng: 179.999, lat: 1 },
      { time: at(10), lng: 180.001, lat: 1 },
      { time: at(12), lng: 181, lat: 1 },
    ])
    const range = passRange(points, pass)
    expect(range).toEqual([1, 3])
    const section = rideSection(measuredRecording(points), range, true)
    expect(section.coords[0][0]).toBeCloseTo(-179.999)
    expect(section.coords.slice(1)).toEqual([
      [179.999, 1],
      [179.999, 1],
    ])
    expect(section.mapCoords[1][0]).toBeCloseTo(-180.001)
    expect(section.lengthM).toBeCloseTo(222, 0)
    expect(checkDraft(section.coords, [...section.coords])).toEqual({ changed: false })
  })
})

describe('extending along the original recording', () => {
  const degrees = 180 / (Math.PI * EARTH_RADIUS_M)
  const row = (lng: number, i: number, lat = 0) => ({ lng, lat, time: new Date(i * 1000).toISOString() })
  const point = (m: number): CoursePoint => [m * degrees, 0]
  const draft = measureCourse([-200, -100, 0].map(point))
  it.each([
    [0, false, false],
    [0.099, false, false],
    [0.1, true, false],
    [4, true, false],
    [5, true, true],
    [30, true, true],
  ] as const)('joins a gap between samples with offset %s m', (m, bridge, confirm) => {
    const track = recordedPoints([-100, 100].map((x, i) => row(x * degrees, i, m * degrees)))
    const line = measuredRecording(track)
    const visits = sourceVisits(line, track, [0, 0])
    expect(visits).toHaveLength(1)
    const [v] = visits
    expect(v.time).toBeCloseTo(500)
    expect(v.offset).toBeCloseTo(m, 6)
    expect(needsBridge(v.offset)).toBe(bridge)
    expect(needsApproval(v.offset)).toBe(confirm)
    const result = applyExtension(draft, extensionPiece(draft, 'end', line, v, line.lengthM))
    expect(result.coords.slice(0, 3)).toEqual(draft.coords)
    expect(result.coords).toHaveLength(bridge ? 5 : 4)
    expect(result.coords.at(-1)).toEqual(line.coords[1])
  })
  it('rejects a pass just outside 30 metres', () => {
    const track = recordedPoints([-100, 100].map((x, i) => row(x * degrees, i, 30.001 * degrees)))
    expect(sourceVisits(measuredRecording(track), track, [0, 0])).toEqual([])
  })
  it('groups stops but separates return visits, preferring the first equally close pass', () => {
    const track = recordedPoints([-100, 10, 10, 15, 100, -100, 100].map((m, i) => row(m * degrees, i)))
    const visits = sourceVisits(measuredRecording(track), track, [0, 0])
    expect(visits).toHaveLength(3)
    expect(closestVisit(visits)).toBe(visits[0])
    expect(closestVisit([{ ...visits[0], offset: 4 }, ...visits.slice(1)])).toBe(visits[1])
    expect(chooseVisit(visits[1])).toEqual({ visit: visits[1], confirmed: false, end: visits[1].at })
  })
  it.each([
    [false, false],
    [false, true],
    [true, false],
    [true, true],
  ])(
    'preserves every draft point at both ends (reversed draft %s, reversed recording %s)',
    (reverseDraft, reverseTrack) => {
      const raw = [-400, -300, -200, -100, 0, 100, 200]
      const track = recordedPoints((reverseTrack ? raw.reverse() : raw).map((m, i) => row(m * degrees, i)))
      const line = measuredRecording(track)
      let current = reverseDraft ? measureCourse([...draft.coords].reverse()) : draft
      for (const side of ['start', 'end'] as const) {
        const start = side === 'start'
        const [v] = sourceVisits(line, track, start ? current.coords[0] : current.coords.at(-1)!)
        const to = (start !== reverseDraft) !== reverseTrack ? 0 : line.lengthM
        expect(runsBack(current, side, line, v.at)(to)).toBe(false)
        expect(runsBack(current, side, line, v.at)(line.lengthM - to)).toBe(true)
        const result = applyExtension(current, extensionPiece(current, side, line, v, to))
        expect(result.coords.slice(start ? 2 : 0, start ? undefined : -2)).toEqual(current.coords)
        expect(result.range[1] - result.range[0]).toBeCloseTo(200)
        current = measureCourse(result.coords)
      }
      expect(current.coords).toEqual(
        (reverseDraft ? [200, 100, 0, -100, -200, -300, -400] : [-400, -300, -200, -100, 0, 100, 200]).map(point),
      )
    },
  )
  it.each(['start', 'end'] as const)('checks the complete extension at the %s for a continuous return', side => {
    const distance = (x: number, y = 0): CoursePoint => [degrees * x, degrees * y]
    const base = side === 'end' ? draft : measureCourse([...draft.coords].reverse())
    function check(points: CoursePoint[], expected: boolean) {
      const line = measureCourse(points)
      const probe = runsBack(base, side, line, 0)
      expect(probe(line.lengthM)).toBe(expected)
      expect(probe(24.99)).toBe(false)
      expect(probe(line.lengthM)).toBe(expected)
      const backwards = measureCourse([...points].reverse())
      expect(runsBack(base, side, backwards, backwards.lengthM)(0)).toBe(expected)
    }
    check([point(0), point(300), point(-100)], true)
    check([point(0), distance(9, 14), distance(2, 3), distance(-60, 5)], true)
    check([point(0), distance(0, 8), distance(-100, 8)], false)
    check([distance(0, 25), distance(-100, 25)], false)
    check([distance(0, 6), distance(-50, 6)], true)
    check([point(0), point(-25)], true)
    check([point(0), point(-24)], false)
    check([point(-100), point(0)], false)
    check([point(0), point(-15), distance(-30, 20), point(-45), point(-58)], false)
  })
  it('keeps only one join when the recording stops on the draft endpoint', () => {
    const track = recordedPoints([-100, 0, 0, 0, 100].map((x, i) => row(x * degrees, i)))
    const line = measuredRecording(track)
    const [visit] = sourceVisits(line, track, [0, 0])
    expect(applyExtension(draft, extensionPiece(draft, 'end', line, visit, line.lengthM)).coords).toEqual([
      ...draft.coords,
      point(100),
    ])
  })
  it('measures an attachment across the date line and saves wrapped longitudes', () => {
    const track = recordedPoints([row(179.999, 0), row(-179.999, 1)])
    const line = measuredRecording(track)
    const draft = measureCourse([
      [179.998, 0],
      [180, 0],
    ])
    const [v] = sourceVisits(line, track, [180, 0])
    expect(v.at).toBeCloseTo(line.lengthM / 2)
    const result = applyExtension(draft, extensionPiece(draft, 'end', line, v, line.lengthM))
    expect(result.coords).toEqual([...draft.coords, [-179.999, 0]])
    expect(checkDraft(result.coords, draft.coords).reason).toBeUndefined()
  })
  it('reports the point limit on the combined course', () => {
    const line = measureCourse(Array.from({ length: 99999 }, (_, i) => point(i)))
    const result = applyExtension(
      draft,
      extensionPiece(draft, 'end', line, { at: 0, offset: 0, time: 0 }, line.lengthM),
    )
    expect(checkDraft(result.coords, draft.coords).reason).toBe('too_many_points')
  })
})
