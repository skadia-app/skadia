import { afterEach, describe, expect, it, vi } from 'vitest'
import { API_BASE, ApiError, clearETagCache, getCachedETag, storeETagForPath } from '@/api/client'
import {
  bindRouteVersion,
  createGpxRoute,
  createRoute,
  updateRoute,
  type RoutePatch,
  type CreateGpxRouteRequest,
} from '@/api/routes'
import { makeFakeRoute } from '@/test-utils/routeFixtures'

const request = {
  operation_id: '00000000-0000-4000-8000-000000000001',
  route: {
    name: 'Path',
    sport_type: 'hiking',
    profile: 'hiking',
    geometry_geojson: '{"type":"LineString","coordinates":[[0,0],[0,0.001]]}',
    waypoints: [
      { id: 'a', type: 'start', latlng: [0, 0] },
      { id: 'b', type: 'end', latlng: [0.001, 0] },
    ],
    segments: [
      {
        from_waypoint: 'a',
        to_waypoint: 'b',
        mode: 'routed',
        smooth: false,
        control_points: [],
        geometry: {
          type: 'LineString',
          coordinates: [
            [0, 0],
            [0, 0.001],
          ],
        },
        distance_m: 111.195,
        elevation_gain: 0,
        elevation_loss: 0,
        gpx_original: true,
        elevation_profile: [
          { dist_m: 0, ele_m: null },
          { dist_m: 111.195, ele_m: 0 },
        ],
      },
    ],
  },
} satisfies CreateGpxRouteRequest

afterEach(() => {
  clearETagCache()
  vi.restoreAllMocks()
})

describe('GPX route creation', () => {
  it.each([
    [201, 1],
    [200, 1],
    [200, 4],
  ])('returns status %i and version %i without binding the route', async (status, version) => {
    const route = { ...makeFakeRoute({ ...request.route, version }), tags: [{ id: 'current' }] }
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json(route, { status, headers: { ETag: `"${version}"` } }))
    storeETagForPath(`/routes/${route.id}`, '"2"')
    const signal = new AbortController().signal
    const copy = { ...request, allow_copy: true, tag_ids: ['00000000-0000-4000-8000-000000000002'] }
    const input = {
      ...copy,
      route: {
        ...request.route,
        id: route.id,
        version,
        tags: route.tags,
        photos: [],
        user_id: 'ignored',
        route_schema_version: 1,
        gpx_edit_version: 1,
        replace_gpx_original: true,
      },
    }
    const result = await createGpxRoute(input, signal)
    expect(result).toEqual({ status, route })
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch).toHaveBeenCalledWith(`${API_BASE}/routes/gpx`, expect.objectContaining({ method: 'POST', signal }))
    expect(JSON.parse(fetch.mock.calls[0][1]!.body as string)).toEqual(copy)
    expect(getCachedETag(`/routes/${route.id}`)).toBe('"2"')
  })

  it('uses the accepted version for metadata and sends replacement consent only on the explicit edit', async () => {
    const route = makeFakeRoute({ version: 1 })
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json(route, { status: 201, headers: { ETag: '"1"' } }))
      .mockResolvedValueOnce(Response.json({ ...route, version: 2 }, { headers: { ETag: '"2"' } }))
      .mockResolvedValueOnce(Response.json({ ...route, version: 3 }))
    const created = await createGpxRoute(request)
    expect(getCachedETag(`/routes/${route.id}`)).toBeUndefined()
    bindRouteVersion(created.route)
    await updateRoute(route.id, { name: 'New name' })
    const edit: RoutePatch = { segments: [], gpx_edit_version: 1, replace_gpx_original: true }
    await updateRoute(route.id, edit)
    expect(JSON.parse(fetch.mock.calls[0][1]!.body as string)).toEqual(request)
    for (const [index, body] of [{ name: 'New name' }, edit].entries()) {
      expect(fetch.mock.calls[index + 1]).toEqual([
        `${API_BASE}/routes/${route.id}`,
        expect.objectContaining({
          method: 'PATCH',
          body: JSON.stringify(body),
          headers: expect.objectContaining({ 'If-Match': `"${index + 1}"` }),
        }),
      ])
    }
  })

  it('retains automatic binding for regular route creation', async () => {
    const route = makeFakeRoute({ version: 1 })
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json(route, { status: 201 }))
    await createRoute({ name: route.name })
    expect(getCachedETag(`/routes/${route.id}`)).toBe('"1"')
  })

  it('does not send an operation cancelled before its turn', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
    const controller = new AbortController()
    controller.abort()
    await expect(createGpxRoute(request, controller.signal)).rejects.toMatchObject({ name: 'AbortError' })
    expect(fetch).not.toHaveBeenCalled()
  })

  it.each(['duplicate', 'operation_conflict'])('propagates the 409 problem code %s without a retry', async code => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      Response.json(
        { code },
        {
          status: 409,
          headers: { 'Content-Type': 'application/problem+json' },
        },
      ),
    )
    await expect(createGpxRoute(request)).rejects.toMatchObject({ name: 'ApiError', status: 409, json: { code } })
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('counts the whole serialized request in UTF-8 bytes before sending', async () => {
    const limit = 12 * 1024 * 1024
    const input = { ...request, route: { ...request.route, description: 'é"\n' } }
    input.route.description += 'a'.repeat(limit - new TextEncoder().encode(JSON.stringify(input)).byteLength)
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json(makeFakeRoute({ version: 1 }), { status: 201 }))
    await createGpxRoute(input)
    expect(new TextEncoder().encode(fetch.mock.calls[0][1]!.body as string).byteLength).toBe(limit)
    input.route.description += 'a'
    await expect(createGpxRoute(input)).rejects.toMatchObject({ status: 413, name: 'ApiError' })
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('does not turn a pending or incomplete response into a successful replay', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json({}, { status: 202 }))
      .mockResolvedValueOnce(Response.json(makeFakeRoute()))
    await expect(createGpxRoute(request)).rejects.toBeInstanceOf(ApiError)
    await expect(createGpxRoute(request)).rejects.toBeInstanceOf(ApiError)
  })
})
