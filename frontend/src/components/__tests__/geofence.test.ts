import { describe, expect, it } from 'vitest'
import { validGeofence } from '../rule-editor/normalize'

describe('geofence dwell', () => {
  const polygon = JSON.stringify({
    type: 'Polygon',
    coordinates: [
      [
        [1, 2],
        [4, 2],
        [1, 4],
        [1, 2],
      ],
    ],
  })
  for (const zone of [
    { shape: 'polygon', polygon },
    { shape: 'circle', lat: 1, lon: 2, radius_m: 5 },
  ]) {
    it(`requires whole seconds including zero for a ${zone.shape}`, () => {
      const value = { ...zone, check: 'dwell', mode: 'outside' }
      expect(validGeofence({ ...value, min_dwell_s: 0 })).toBe(true)
      for (const min_dwell_s of [undefined, -1, 0.1]) {
        expect(validGeofence({ ...value, min_dwell_s })).toBe(false)
      }
    })
  }
})
