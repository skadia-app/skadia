import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import type { QueryClient } from '@tanstack/react-query'
import type { Capabilities } from '@/api/routes'
import {
  useRoutePlanner,
  createCurrentStateFixture,
  addToastMock,
  computeInternalRouteMock,
  makeTestRoute,
} from './useRoutePlanner.test-support'

describe('useRoutePlanner routing profile', () => {
  let qc: QueryClient
  const { reset, wrapper, renderReady } = createCurrentStateFixture()

  beforeEach(async () => {
    qc = await reset()
    const { getProfileDefaults } = await import('@/api/routes')
    vi.mocked(getProfileDefaults).mockClear()
  })

  const calculatedProfiles = () => computeInternalRouteMock.mock.calls.map(call => call[2])

  it('plans with the name of the profile and asks for no defaults', async () => {
    const { getProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'mtb')
    const { result } = await renderReady()
    expect(result.current.profile.config).toEqual({ profile: 'mtb' })

    await act(async () => {
      await result.current.addWaypoint([47, 11])
      await result.current.addWaypoint([47.1, 11.1])
    })

    expect(calculatedProfiles()).toEqual([{ profile: 'mtb' }])
    expect(getProfileDefaults).not.toHaveBeenCalled()
  })

  it.each([null, 'outdoor', 'fastbike'])('starts with hiking when the browser remembers %s', async stored => {
    if (stored) localStorage.setItem('skadia-routing-profile', stored)
    const { result } = await renderReady()
    expect(result.current.profile.name).toBe('hiking')
  })

  it.each([
    ['outdoor', 'cycling', 'mountain', 'mtb'],
    ['hiking-mountain', 'hiking', undefined, 'hiking'],
    ['fastbike', 'cycling', 'road', 'road'],
    ['fastbike', 'cycling', undefined, 'trekking'],
    ['gravel', 'cycling', 'mountain', 'gravel'],
  ])('recalculates a route saved with %s for %s %s with %s', async (profile, sport_type, sub_type, expected) => {
    const before = expected === 'gravel' ? 'mtb' : 'gravel'
    localStorage.setItem('skadia-routing-profile', before)
    const { result } = await renderReady()
    expect(result.current.profile.name).toBe(before)

    act(() => result.current.loadRoute(makeTestRoute({ profile, sport_type, sub_type })))
    expect(result.current.profile.name).toBe(expected)

    await act(async () => {
      await result.current.moveWaypoint('wp2', [47.2, 11.2])
    })
    expect(calculatedProfiles()).toMatchObject([{ profile: expected }])
  })

  it('takes the profile of the last loaded route', async () => {
    const { result } = await renderReady()
    const draft = makeTestRoute({ profile: 'mtb' })
    const newSegments = makeTestRoute().segments
    act(() => {
      result.current.loadRouteDraft(draft)
      draft.profile = 'road'
      draft.segments = newSegments
      result.current.loadRouteDraft(draft)
    })
    expect(result.current.profile.name).toBe('road')
    expect(result.current.segments).toBe(newSegments)
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('does not recalculate when the profile keeps its values', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(makeTestRoute()))
    await act(async () => {
      await result.current.profile.setAndRecalculate({ profile: 'hiking' })
    })
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('routes waypoints set before the available routers are known', async () => {
    const { getCapabilities } = await import('@/api/routes')
    const capabilities = await getCapabilities()
    let arrive!: () => void
    vi.mocked(getCapabilities).mockReturnValueOnce(
      new Promise<Capabilities>(resolve => {
        arrive = () => resolve(capabilities)
      }),
    )
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await act(async () => {
      await result.current.addWaypoint([47, 11])
      await result.current.addWaypoint([47.1, 11.1])
    })
    expect(computeInternalRouteMock).not.toHaveBeenCalled()

    await act(async () => arrive())
    await waitFor(() => expect(result.current.segments).toHaveLength(1))
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(result.current.isCalculating).toBe(false)
  })

  it('keeps the loaded line visible while a new profile is calculated', async () => {
    let resolveRoute!: (value: GeoJSON.FeatureCollection) => void
    computeInternalRouteMock.mockImplementationOnce(
      () =>
        new Promise(resolve => {
          resolveRoute = resolve
        }),
    )

    const route = makeTestRoute()
    const { result } = await renderReady()

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)

    await act(async () => {
      void result.current.profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 })
    })

    expect(result.current.isCalculating).toBe(true)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(route.segments[0].geometry?.coordinates)

    await act(async () => {
      resolveRoute({
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11, 47, 500],
                [11.2, 47.2, 520],
              ],
            },
            properties: { distance_m: 5000, ascent_m: 100, descent_m: 20 },
          },
        ],
      })
    })

    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].distance_m).toBe(5000)
  })

  it.each([
    ['fastbike', 'fastbike'],
    ['my-own-profile', 'my-own-profile'],
    // Earlier versions stored the profile of the built-in router.
    ['hiking', 'hiking-mountain'],
    ['road', 'fastbike'],
  ])('opens a BRouter route stored with the profile %s with %s', async (stored, expected) => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    act(() => result.current.loadRoute(makeTestRoute({ routing_engine: 'brouter', profile: stored })))
    expect(result.current.brouterProfile).toBe(expected)
  })

  it('plans and saves with BRouter when the built-in router is unavailable', async () => {
    const routesMod = await import('@/api/routes')
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = routesMod
    const computeRouteSpy = vi.spyOn(routesMod, 'computeRoute').mockResolvedValue({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          properties: { distance_m: 1200, elevation_gain: 50, elevation_loss: 20 },
        },
      ],
    } as any)
    const createRouteSpy = vi.spyOn(routesMod, 'createRoute').mockResolvedValue({
      id: 'brouter-saved-1',
      name: 'BRouter Route',
      profile: 'hiking',
      sport_type: 'hiking',
      waypoints: [],
      segments: [],
      routing_engine: 'brouter',
      created_at: '',
      updated_at: '',
    } as any)
    vi.mocked(getCapabilities).mockResolvedValueOnce({
      routing: true,
      brouter: true,
      badrouter: false,
      offline_map: false,
      surface_enrichment: false,
      dem_correction: false,
      isochrone: false,
      route_suggestion: false,
      ml_service: false,
      import_path_enabled: false,
      features: {
        routing: { configured: true, available: true },
        brouter: { configured: true, available: true },
        badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        route_suggestion: { configured: true, available: false, reason: 'missing_artifacts' },
      },
    } as any)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(result.current.routingEngine).toBe('brouter')
      })

      // BRouter waypoint planning + saving must work without the built-in router.
      await act(async () => {
        result.current.addWaypoint([47.0, 11.0])
        result.current.addWaypoint([47.1, 11.1])
      })
      await waitFor(() => {
        expect(computeRouteSpy).toHaveBeenCalled()
        expect(result.current.segments).toHaveLength(1)
      })

      await act(async () => {
        await result.current.profile.saveRouteAsync({ name: 'BRouter Route' })
      })
      expect(createRouteSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'BRouter Route',
          routing_engine: 'brouter',
          profile: 'hiking-mountain',
        }),
      )

      // Also verify loadRoute and loadRouteDraft keep the profile of the route.
      act(() => {
        result.current.loadRoute({
          id: 'route-core-1',
          profile: 'mtb',
          sport_type: 'mountain_biking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      expect(result.current.profile.name).toBe('mtb')

      act(() => {
        result.current.loadRouteDraft({
          id: 'route-core-2',
          profile: 'road',
          sport_type: 'cycling',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Draft Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      expect(result.current.profile.name).toBe('road')

      expect(fetchProfileDefaults).not.toHaveBeenCalled()
      expect(addToastMock).not.toHaveBeenCalled()
    } finally {
      computeRouteSpy.mockRestore()
      createRouteSpy.mockRestore()
    }
  })

  it('keeps a loaded route unchanged when the built-in router becomes available', async () => {
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'hiking')
    computeInternalRouteMock.mockClear()
    vi.mocked(getCapabilities)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: false,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        },
      } as any)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: true,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: true },
        },
      } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.routingEngine).toBe('brouter')
    })

    act(() => {
      result.current.loadRoute({
        id: 'route-mtb-saved',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        routing_engine: 'badrouter',
        waypoints: [
          { id: 'w1', latlng: [47.0, 11.0], type: 'start' },
          { id: 'w2', latlng: [47.1, 11.1], type: 'end' },
        ],
        segments: [
          {
            from_waypoint: 'w1',
            to_waypoint: 'w2',
            mode: 'routed',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11.0, 47.0],
                [11.1, 47.1],
              ],
            },
            control_points: [],
            smooth: true,
            distance_m: 1500,
            elevation_gain: 80,
            elevation_loss: 20,
          },
        ],
        total_distance_m: 1500,
        total_elevation_gain: 80,
        total_elevation_loss: 20,
        name: 'Saved MTB Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    // Simulate capabilities refetch transitioning badrouter false -> true
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['capabilities'] })
    })

    await waitFor(() => {
      expect(getCapabilities).toHaveBeenCalledTimes(2)
    })

    expect(result.current.profile.name).toBe('mtb')
    expect(fetchProfileDefaults).not.toHaveBeenCalled()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })
})
