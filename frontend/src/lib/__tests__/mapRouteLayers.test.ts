import { describe, expect, it } from 'vitest'
import type * as maplibregl from 'maplibre-gl'
import { enforceRouteLayersOnTop } from '../mapRouteLayers'

describe('enforceRouteLayersOnTop', () => {
  it('keeps waypoint names above the route and below the markers', () => {
    const stack = [
      'route-planner-waypoints-name',
      'route-planner-waypoints',
      'route-planner-line',
      'route-planner-waypoints-label',
      'pois',
    ]
    const map = {
      getLayer: (id: string) => (stack.includes(id) ? { id } : undefined),
      moveLayer: (id: string) => stack.push(...stack.splice(stack.indexOf(id), 1)),
    } as unknown as maplibregl.Map

    enforceRouteLayersOnTop(map)

    expect(stack).toEqual([
      'pois',
      'route-planner-line',
      'route-planner-waypoints-name',
      'route-planner-waypoints',
      'route-planner-waypoints-label',
    ])
  })
})
