import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import type { QueryClient } from '@tanstack/react-query'
import type { ProfileConfig } from '@/lib/routingProfiles'
import {
  useRoutePlanner,
  createNullProfileFixture,
  addToastMock,
  computeInternalRouteMock,
  makeTestRoute,
} from './useRoutePlanner.test-support'

describe('useRoutePlanner profile lifecycle without an initial profile', () => {
  let qc: QueryClient
  const { reset, wrapper } = createNullProfileFixture()

  beforeEach(async () => {
    qc = await reset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    // Loading a route can leave a one-shot mount response unconsumed.
    vi.mocked(fetchProfileDefaults).mockReset()
    vi.mocked(fetchProfileDefaults).mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    } as any)
  })

  it('starts with profile.status === loading before server fetch', () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')
  })

  it('populates profile to ready after server fetch resolves', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    const hikingProfile = { profile: 'hiking', uphill_cost: 7 } as any
    vi.mocked(getProfileDefaults).mockReturnValue(hikingProfile)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('hiking')
    }
  })

  it('shows error toast when mount-fetch fails; profile.status stays loading', async () => {
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(new Error('network'))

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: expect.stringContaining('Profil-Defaults'),
        }),
      )
    })
    expect(result.current.profile.status).toBe('loading')
  })

  it('addWaypoint before mount-fetch resolves does not crash (profile still loading)', async () => {
    let resolveMount: (v: any) => void
    const mountPromise = new Promise<any>(r => {
      resolveMount = r
    })
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockImplementationOnce(() => mountPromise)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')

    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })

    expect(result.current.waypoints.length).toBeGreaterThan(0)

    await act(async () => {
      resolveMount({ profile: 'hiking', uphill_cost: 7 })
      await new Promise(r => setTimeout(r, 0))
    })
  })

  it('Profilwechsel behaelt geladene Route sichtbar waehrend Neuberechnung laeuft', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    let resolveRoute!: (value: GeoJSON.FeatureCollection) => void
    computeInternalRouteMock.mockImplementationOnce(
      () =>
        new Promise(resolve => {
          resolveRoute = resolve
        }),
    )

    const route = makeTestRoute()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)

    const readyProfile = result.current.profile
    if (readyProfile.status !== 'ready') {
      throw new Error('profile defaults not ready')
    }
    await act(async () => {
      void readyProfile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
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

  it('mount-fetch does not overwrite profileConfig set by loadRoute', async () => {
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    const { getProfileDefaults, cacheServerDefaults, serverResponseToConfig } = await import('@/lib/routingProfiles')
    type DefaultsResponse = Awaited<ReturnType<typeof fetchProfileDefaults>>

    let resolveMountFetch!: (value: DefaultsResponse) => void
    const mountFetchPromise = new Promise<DefaultsResponse>(resolve => {
      resolveMountFetch = resolve
    })
    vi.mocked(fetchProfileDefaults).mockReturnValueOnce(mountFetchPromise)

    const mtbProfileConfig: ProfileConfig = { profile: 'mtb', uphill_cost: 5 }
    const hikingDefaults: DefaultsResponse & { snap_threshold_m: number | null } = {
      profile: 'hiking',
      uphill_cost: 7,
      downhill_cost: null,
      uphill_cutoff_pct: null,
      downhill_cutoff_pct: null,
      elev_penalty_buffer_m: null,
      elev_max_buffer_m: null,
      elev_buffer_reduce: null,
      max_sac_scale: null,
      sac_preferred: null,
      max_mtb_scale: null,
      max_via_ferrata: null,
      allow_unscaled_via_ferrata: null,
      max_trail_visibility: null,
      trail_visibility_penalty: null,
      allow_steps: null,
      allow_ferries: null,
      forest_bonus: null,
      noise_penalty: null,
      traffic_penalty: null,
      protected_bonus: null,
      cycleroute_boost: null,
      hikeroute_boost: null,
      wet_weather: null,
      path_preference: null,
      turn_cost: null,
      initial_cost_road: null,
      pass0_coefficient: null,
      path_cost: null,
      track_cost: null,
      track_grade1_cost: null,
      track_grade2_cost: null,
      track_grade3_cost: null,
      track_grade4_cost: null,
      track_grade5_cost: null,
      footway_cost: null,
      cycleway_cost: null,
      bridleway_cost: null,
      pedestrian_cost: null,
      residential_cost: null,
      service_cost: null,
      unclassified_cost: null,
      tertiary_cost: null,
      secondary_cost: null,
      primary_cost: null,
      snap_threshold_m: null,
    }
    const profileCache = new Map<string, ProfileConfig>([['mtb', mtbProfileConfig]])
    vi.mocked(getProfileDefaults).mockImplementation(name => {
      const cached = profileCache.get(name)
      return cached ? { ...cached } : null
    })
    vi.mocked(cacheServerDefaults).mockImplementation((name, response) => {
      profileCache.set(name, serverResponseToConfig(response))
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(fetchProfileDefaults).toHaveBeenCalledTimes(1)
      expect(fetchProfileDefaults).toHaveBeenCalledWith('hiking')
    })
    expect(result.current.profile.status).toBe('loading')

    act(() => {
      result.current.loadRoute({
        id: 'route-1',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Test Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    expect(result.current.profile).toMatchObject({ status: 'ready', name: 'mtb' })
    expect(result.current.profile).toHaveProperty('config', mtbProfileConfig)

    await act(async () => {
      resolveMountFetch(hikingDefaults)
      await mountFetchPromise
    })
    await waitFor(() => {
      expect(cacheServerDefaults).toHaveBeenCalledWith('hiking', hikingDefaults)
      expect(profileCache.get('hiking')).toStrictEqual({ profile: 'hiking', uphill_cost: 7 })
    })

    expect(result.current.profile).toMatchObject({ status: 'ready', name: 'mtb' })
    expect(result.current.profile).toHaveProperty('config', mtbProfileConfig)
  })

  it('skips profile-defaults hydration, suppresses error toast, and keeps BRouter planning/saving operational when badrouter is unavailable', async () => {
    const routesMod = await import('@/api/routes')
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = routesMod
    vi.mocked(fetchProfileDefaults).mockClear()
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
        expect(result.current.profile.status).toBe('ready')
      })

      // BRouter waypoint planning + saving must work without BadRouter profile defaults.
      await act(async () => {
        result.current.addWaypoint([47.0, 11.0])
        result.current.addWaypoint([47.1, 11.1])
      })
      await waitFor(() => {
        expect(computeRouteSpy).toHaveBeenCalled()
        expect(result.current.segments).toHaveLength(1)
      })

      const readyProfile = result.current.profile
      expect(readyProfile.status).toBe('ready')
      if (readyProfile.status === 'ready') {
        await act(async () => {
          await readyProfile.saveRouteAsync({ name: 'BRouter Route' })
        })
      }
      expect(createRouteSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'BRouter Route',
          routing_engine: 'brouter',
        }),
      )

      // Also verify loadRoute and loadRouteDraft preserve loaded profile name and skip BadRouter fetch.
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
      expect(result.current.profile.status).toBe('ready')
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('mtb')
      }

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
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('road')
      }

      expect(fetchProfileDefaults).not.toHaveBeenCalled()
      expect(addToastMock).not.toHaveBeenCalled()
    } finally {
      computeRouteSpy.mockRestore()
      createRouteSpy.mockRestore()
    }
  })

  it('does not overwrite loaded route profile or trigger recalculateAll when badrouter transitions false -> true', async () => {
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'hiking')
    vi.mocked(fetchProfileDefaults).mockClear()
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

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }
    expect(fetchProfileDefaults).not.toHaveBeenCalled()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('treats 503 feature_unavailable from profile-defaults gracefully without error toast or clearing stored profile', async () => {
    const { ApiError } = await import('@/api/client')
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'mtb')
    vi.mocked(fetchProfileDefaults).mockClear()
    const unavailableErr = new ApiError(503, '{"code":"feature_unavailable"}', {
      status: 503,
      code: 'feature_unavailable',
      detail: 'feature badrouter is unavailable: missing_artifacts',
    })
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(unavailableErr).mockRejectedValueOnce(unavailableErr)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('mtb')
        expect(result.current.profile.status).toBe('ready')
      })

      act(() => {
        result.current.loadRoute({
          id: 'route-503-race',
          profile: 'hiking',
          sport_type: 'hiking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Race Route',
          created_at: '',
          updated_at: '',
        } as any)
      })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('hiking')
      })

      expect(addToastMock).not.toHaveBeenCalled()
      expect(localStorage.getItem('skadia-routing-profile')).toBe('mtb')
    } finally {
      localStorage.removeItem('skadia-routing-profile')
      vi.mocked(fetchProfileDefaults).mockResolvedValue({
        profile: 'hiking',
        uphill_cost: 7,
      } as any)
    }
  })
})
