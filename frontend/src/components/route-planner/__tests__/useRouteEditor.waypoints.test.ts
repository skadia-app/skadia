import { describe, expect, it } from 'vitest'
import { buildWaypointGeoJSON } from '../useRouteEditor'

describe('buildWaypointGeoJSON', () => {
  it('carries the name of named waypoints only', () => {
    const { features } = buildWaypointGeoJSON([
      { id: 'a', latlng: [47, 11], type: 'start' },
      { id: 'b', latlng: [47.1, 11], type: 'via', poi_name: 'Test spring' },
      { id: 'c', latlng: [47.2, 11], type: 'end', poi_name: '' },
    ])
    expect(features.map(f => f.properties?.name)).toEqual([undefined, 'Test spring', undefined])
    expect(features.map(f => 'name' in f.properties!)).toEqual([false, true, false])
  })
})
