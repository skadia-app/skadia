import { describe, expect, it } from 'vitest'
import { measuredRecording, passRange, preferredPass, recordedPoints, rideSection } from './rideCourse'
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
