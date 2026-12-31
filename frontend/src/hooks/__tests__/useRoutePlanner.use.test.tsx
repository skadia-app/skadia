import { act } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PlannedRoute } from '@/api/routes'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'
import { createCurrentStateFixture, makeTestRoute } from './useRoutePlanner.test-support'

const use = (routing_engine: string, profile: string, sport_type = '') => ({ routing_engine, profile, sport_type })

describe('what the planned route is used for', () => {
  const { reset, renderReady } = createCurrentStateFixture()
  beforeEach(reset)

  it('is known from the chosen profile of the chosen router', async () => {
    const { result } = await renderReady()
    expect(result.current.use).toEqual(use('badrouter', 'hiking'))
    act(() => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    expect(result.current.use).toEqual(use('badrouter', 'mtb'))
    act(() => result.current.setRoutingEngine('brouter'))
    act(() => result.current.setBrouterProfile('shortest'))
    expect(result.current.use).toEqual(use('brouter', 'shortest'))
  })

  it('includes the own sport of a route, but not for the next one', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(makeTestRoute({ sport_type: 'cycling', profile: 'gravel' })))
    expect(result.current.use).toEqual(use('badrouter', 'gravel', 'cycling'))

    act(() => result.current.clear())
    act(() => result.current.profile.setAndRecalculate({ profile: 'hiking' }))
    expect(result.current.sportType).toBe('cycling')
    expect(result.current.use).toEqual(use('badrouter', 'hiking'))
    act(() => result.current.undo())
    act(() => result.current.undo())
    expect(result.current.use).toEqual(use('badrouter', 'gravel', 'cycling'))
  })

  it('does not count a profile that only stands in for an unknown one', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(makeTestRoute({ sport_type: 'unknown', profile: 'outdoor' })))
    expect(result.current.profile.name).toBe('hiking')
    expect(result.current.use).toEqual(use('badrouter', '', 'unknown'))
    act(() => result.current.profile.setAndRecalculate({ profile: 'trekking' }))
    expect(result.current.use).toEqual(use('badrouter', 'trekking', 'unknown'))
    act(() => result.current.undo())
    expect(result.current.use).toEqual(use('badrouter', '', 'unknown'))
  })

  it('does not take over the profile of the route before when BRouter saved none', async () => {
    const { result } = await renderReady()
    act(() => result.current.setRoutingEngine('brouter'))
    act(() => result.current.setBrouterProfile('hiking-mountain'))
    act(() =>
      result.current.loadRoute(
        makeTestRoute({ sport_type: 'unknown', profile: '', routing_engine: 'brouter' } as never),
      ),
    )
    expect(result.current.use).toEqual(use('brouter', '', 'unknown'))
  })

  it('has gaps where a saved leg has no line', async () => {
    const { result } = await renderReady()
    const route = makeTestRoute({})
    act(() => result.current.loadRoute(route))
    expect(result.current.hasGaps).toBe(false)
    const [leg, ...others] = route.segments
    act(() => result.current.loadRoute({ ...route, segments: [{ ...leg, geometry: undefined }, ...others] }))
    expect(result.current.hasGaps).toBe(true)
  })

  it('knows the profile of a route saved with BRouter, but not its substitute in the other router', async () => {
    const { result } = await renderReady()
    act(() =>
      result.current.loadRoute(
        makeTestRoute({ sport_type: 'hiking', profile: 'my-profile', routing_engine: 'brouter' } as never),
      ),
    )
    expect(result.current.use).toEqual(use('brouter', 'my-profile', 'hiking'))
    act(() => result.current.setRoutingEngine('badrouter'))
    expect(result.current.use).toEqual(use('badrouter', '', 'hiking'))
  })

  it('follows an accepted suggestion, its undo and saving', async () => {
    const { createRoute } = await import('@/api/routes')
    const { result } = await renderReady()
    act(() => result.current.loadSuggestion(makeFakeSuggestion({ profile: 'mtb' })))
    expect(result.current.use).toEqual(use('badrouter', 'mtb'))
    act(() => result.current.undo())
    expect(result.current.use).toEqual(use('badrouter', 'hiking'))
    act(() => result.current.redo())

    vi.mocked(createRoute).mockImplementationOnce(
      async route => ({ ...route, id: 'ride', sport_type: 'cycling' }) as PlannedRoute,
    )
    await act(async () => {
      await result.current.profile.saveRouteAsync({ name: 'Ride', sport_type: 'cycling' })
    })
    expect(result.current.use).toEqual(use('badrouter', 'mtb', 'cycling'))
  })
})
