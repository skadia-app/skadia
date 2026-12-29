import { File as LocalFile } from 'node:buffer'
import { describe, expect, it } from 'vitest'
import { parseGpx } from '@/lib/gpx/parse'
import { UUID_PATTERN } from '@/lib/uuid'
import { buildGpxRoute, gpxMetadataError, suggestGpxMetadata } from '../routePlanner/gpxRoute'
import { prepareGpxRouteSave, routePayload } from '../routePlanner/routePayload'
import { INITIAL_STATE, sportOf } from '../routePlanner/state'

async function readLine() {
  const xml = `<gpx version="1.1"><metadata><name>Test</name></metadata>
    <trk><type>E_Mountain_Biking</type><trkseg>
    <trkpt lat="3" lon="4"><ele>0</ele></trkpt><trkpt lat="3.1" lon="4"><ele>20</ele></trkpt>
    <trkpt lat="3" lon="4"/></trkseg></trk></gpx>`
  const result = await parseGpx(new LocalFile([xml], 'ignored.gpx') as unknown as File)
  if ('error' in result) throw new Error(result.error)
  return result.preview.lines[0]
}

const fallback = (number: number) => `Route ${number}`
const metadata = { name: ' Circuit ', sport_type: 'cycling', sub_type: 'mountain', is_electric: true }

describe('GPX route drafts', () => {
  it('reserves the part suffix, counts codepoints and never truncates input', async () => {
    const line = await readLine()
    expect(suggestGpxMetadata(line, ' Test ', fallback)).toEqual({ ...metadata, name: 'Test' })
    expect(suggestGpxMetadata({ ...line, type: 'not-a-sport' }, '', fallback)).toMatchObject({
      name: 'Route 1',
      sport_type: 'unknown',
      sub_type: '',
      is_electric: false,
    })
    const name = '🗻'.repeat(200)
    const suggestion = suggestGpxMetadata({ ...line, name, part: 2, parts: 3 }, 'Test', fallback)
    expect(suggestion.name).toBe('🗻'.repeat(195) + '… (2)')
    expect(gpxMetadataError({ ...metadata, name: '   ' + name })).toBeNull()
    for (const invalid of ['  ', name + '!']) {
      expect(buildGpxRoute(line, { ...metadata, name: invalid })).toEqual({ error: 'name' })
    }
    expect(buildGpxRoute(line, { ...metadata, sub_type: 'trail' })).toEqual({ error: 'sport' })
    expect(buildGpxRoute(line, { ...metadata, sport_type: 'unknown', sub_type: '' })).toEqual({ error: 'sport' })
  })

  it('uses the same immutable round trip for direct creation, copy confirmation and the first planner save', async () => {
    const line = await readLine()
    const first = buildGpxRoute(line, metadata)
    if ('error' in first) throw new Error(first.error)
    const { route, draft } = first
    expect(route).toMatchObject({
      name: 'Circuit',
      profile: 'mtb',
      is_electric: true,
      total_distance_m: line.distanceM,
      elevation_profile: line.profile,
    })
    expect(route.waypoints.map(w => w.latlng)).toEqual([
      [3, 4],
      [3, 4],
    ])
    const [from, to] = route.waypoints
    expect(from.id).toMatch(UUID_PATTERN)
    expect(to.id).not.toEqual(from.id)
    expect(route.segments).toEqual([
      {
        from_waypoint: from.id,
        to_waypoint: to.id,
        mode: 'routed',
        smooth: false,
        control_points: [],
        gpx_original: true,
        distance_m: line.distanceM,
        elevation_gain: 20,
        elevation_loss: 0,
        elevation_profile: line.profile,
        geometry: { type: 'LineString', coordinates: line.coordinates },
      },
    ])
    expect(JSON.parse(route.geometry_geojson)).toEqual(route.segments[0].geometry)
    for (const key of [
      'id',
      'version',
      'photos',
      'tags',
      'routing_engine',
      'total_elevation_gain',
      'total_elevation_loss',
    ]) {
      expect(JSON.parse(JSON.stringify(route))).not.toHaveProperty(key)
    }
    expect(draft.segments).toBe(route.segments)
    expect(draft.segments[0].geometry?.coordinates).not.toBe(line.coordinates)
    const changed = buildGpxRoute(line, { ...metadata, name: 'Other' })
    if ('error' in changed) throw new Error(changed.error)
    expect(changed.route.waypoints).toBe(route.waypoints)
    expect(JSON.stringify(buildGpxRoute(line, { ...metadata }))).toBe(JSON.stringify(first))
    const state = { ...INITIAL_STATE, ...sportOf(draft), waypoints: draft.waypoints, segments: draft.segments }
    expect(routePayload(state)).toBeNull()
    const prepared = prepareGpxRouteSave(state, metadata)
    expect(JSON.stringify(prepared.route)).toBe(JSON.stringify(route))
    const a = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
    const b = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
    const tags = prepareGpxRouteSave(state, {
      ...metadata,
      tag_ids: [b, a, b.toUpperCase()],
      description: ' Description ',
    })
    expect(tags).toMatchObject({ tag_ids: [a, b], route: { description: 'Description' } })
    expect(tags.route).not.toHaveProperty('tag_ids')
  })
})
