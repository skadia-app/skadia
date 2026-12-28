import { describe, expect, it } from 'vitest'
import { parseCoordinateSearch } from './coordinateSearch'
import { formatMapCoordinates } from './mapCoordinates'

describe('parseCoordinateSearch', () => {
  it('retains the input precision and reads latitude first', () => {
    expect(parseCoordinateSearch('  +12.3456789 \t, -45.6789012  ')).toEqual({
      kind: 'coordinate',
      point: { lat: 12.3456789, lng: -45.6789012 },
    })
  })

  it.each([
    { lat: 85.0511, lng: 180 },
    { lat: -85.0511, lng: -180 },
    { lat: 0, lng: 0 },
  ])('round-trips the shared display format at $lat, $lng', point => {
    expect(parseCoordinateSearch(formatMapCoordinates(point))).toEqual({ kind: 'coordinate', point })
  })

  it.each(['85.0511001, 0', '-85.0511001, 0', '0, 180.0000001', '0, -180.0000001', '0, 360', '120, 45'])(
    'rejects %s before rounding or wrapping',
    query => {
      expect(parseCoordinateSearch(query)).toEqual({ kind: 'coordinateRange' })
    },
  )

  it('rejects numbers too large to represent', () => {
    expect(parseCoordinateSearch(`0, ${'9'.repeat(310)}`)).toEqual({ kind: 'coordinateRange' })
  })

  it.each(['12.345678', '12.345678 -45.678901', '12°, 45°', '12,34, 45,67', '.12, 45', '12., 45', ','])(
    'handles malformed coordinate input %s locally',
    query => {
      expect(parseCoordinateSearch(query)).toEqual({ kind: 'coordinateFormat' })
    },
  )

  it.each(['', ' 12345 ', '12 Example Street, Exampletown'])('leaves %j to place search', query => {
    expect(parseCoordinateSearch(query)).toBeNull()
  })
})
