import { act, renderHook } from '@testing-library/react'
import type * as maplibregl from '@/lib/maplibre'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RouteSegment } from '@/api/routes'
import { buildControlPointGeoJSON, DRAG_START_PX, useRouteEditor, type RoutePlannerState } from '../useRouteEditor'

vi.mock('maplibre-gl', () => {
  class Popup {
    setLngLat = () => this
    setDOMContent = (content: HTMLElement) => {
      popups.push(content)
      return this
    }
    addTo = () => this
    remove = () => {}
  }
  return { Popup, default: { Popup } }
})
const popups = vi.hoisted((): HTMLElement[] => [])

type Handler = (event: unknown) => void
type Button = { button?: number; ctrlKey?: boolean }
type Press = { to: number[]; menuAt: 'press' | 'release'; during: () => void; clickedOn: Hit[] }
type Hit = { layer: string; properties: Record<string, unknown> }

/** A map where one pixel is a thousandth of a degree. */
function createMap() {
  const handlers: { event: string; layer: string | null; handler: Handler }[] = []
  const canvas = document.createElement('canvas')
  const drawn = new Map<string, GeoJSON.FeatureCollection>()
  const known: Record<string, unknown> = {
    on: (event: string, layer: string | Handler, handler?: Handler) =>
      handlers.push(
        typeof layer === 'string' ? { event, layer, handler: handler! } : { event, layer: null, handler: layer },
      ),
    isStyleLoaded: () => true,
    getCanvas: () => canvas,
    getSource: (id: string) => ({ setData: (data: GeoJSON.FeatureCollection) => drawn.set(id, data) }),
    getLayer: () => ({}),
    project: ([lng, lat]: number[]) => ({ x: lng * 1000, y: lat * 1000 }),
    dragPan: { enable: vi.fn(), disable: vi.fn() },
  }
  let hits: Hit[] = []
  known.queryRenderedFeatures = (_: unknown, { layers }: { layers: string[] }) =>
    hits.filter(hit => layers.includes(hit.layer))
  const map = new Proxy(known, { get: (target, name: string) => (target[name] ??= vi.fn()) })

  const fire = (event: string, [x, y]: number[], originalEvent: Button) => {
    const e = {
      point: { x, y, dist: (other: { x: number; y: number }) => Math.hypot(other.x - x, other.y - y) },
      lngLat: { lng: x / 1000, lat: y / 1000 },
      originalEvent: { button: 0, ctrlKey: false, clientX: x, clientY: y, ...originalEvent },
      preventDefault: vi.fn(),
    }
    for (const { event: name, layer, handler } of handlers) {
      if (name !== event) continue
      const features = hits.filter(hit => hit.layer === layer)
      if (layer === null || features.length > 0) act(() => handler({ ...e, features }))
    }
  }
  /** What happens while a button is held, or at its release. */
  const release = (originalEvent: Button = {}) =>
    act(() => void window.dispatchEvent(new MouseEvent('mouseup', originalEvent)))
  /**
   * A press at a place with these features, optionally moved before the
   * release. Systems open the menu at the press or at the release. A map that
   * changes its size meanwhile forgets the press and reports a click after a
   * long way too, here on the features `clickedOn`.
   */
  const press = (
    at: number[],
    under: Hit[],
    { to = at, menuAt = 'press', during, clickedOn, ...originalEvent }: Button & Partial<Press> = {},
  ) => {
    hits = under
    fire('mousedown', at, originalEvent)
    const isMenu = originalEvent.button === 2 || originalEvent.ctrlKey
    if (isMenu && menuAt === 'press') fire('contextmenu', at, originalEvent)
    if (to !== at) fire('mousemove', to, originalEvent)
    during?.()
    fire('mouseup', to, originalEvent)
    release(originalEvent)
    if (isMenu && menuAt === 'release') fire('contextmenu', to, originalEvent)
    hits = clickedOn ?? hits
    const isClick = clickedOn || Math.hypot(to[0] - at[0], to[1] - at[1]) < DRAG_START_PX
    if (!isMenu && isClick) fire('click', to, originalEvent)
  }
  /** A new style of the map drops what the editor has added. */
  const loseSources = () => {
    known.getSource = () => undefined
  }
  return { map: map as unknown as maplibregl.Map, press, release, fire, drawn, loseSources }
}

// a and b are joined by a way, b and c by a drawn line with one point in between.
const A = [1000, 1000]
const B = [1200, 1000]
const C = [1400, 1000]
const SHAPE = [1300, 1000]
const place = ([x, y]: number[]): [number, number] => [y / 1000, x / 1000]
const leg = (from: string, to: string, mode: RouteSegment['mode'], points: number[][]): RouteSegment => ({
  from_waypoint: from,
  to_waypoint: to,
  mode,
  geometry: { type: 'LineString', coordinates: points.map(([x, y]) => [x / 1000, y / 1000]) },
  control_points: mode === 'offroad' ? points.map(place) : [],
  smooth: false,
  distance_m: 1000,
  elevation_gain: 0,
  elevation_loss: 0,
})
const segments = [leg('a', 'b', 'routed', [A, B]), leg('b', 'c', 'offroad', [B, SHAPE, C])]

const waypoint = (id: string): Hit => ({ layer: 'route-planner-waypoints', properties: { id } })
const shapePoint: Hit = {
  layer: 'route-planner-control-points',
  properties: { segment_from: 'b', segment_to: 'c', cp_index: 1 },
}
const way: Hit = {
  layer: 'route-planner-line-hit',
  properties: { mode: 'routed', segment_from: 'a', segment_to: 'b' },
}
const drawing: Hit = {
  layer: 'route-planner-offroad',
  properties: { mode: 'offroad', segment_from: 'b', segment_to: 'c' },
}
const RIGHT = { button: 2 }
const CTRL = { ctrlKey: true }
const drawnLeg = { from: 'b', to: 'c' }

describe('useRouteEditor mouse', () => {
  const actions = {
    addWaypoint: vi.fn(),
    moveWaypoint: vi.fn(),
    removeWaypoint: vi.fn(),
    insertWaypoint: vi.fn(() => 'new'),
    setWaypointType: vi.fn(),
    makeSegmentOffroad: vi.fn(),
    putSegmentOnWays: vi.fn(),
    updateControlPoint: vi.fn(),
    insertControlPoint: vi.fn(),
    removeControlPoint: vi.fn(),
  }
  const onContextMenu = vi.fn()

  beforeEach(() => {
    vi.clearAllMocks()
    popups.length = 0
  })

  function setup() {
    const { map, ...mouse } = createMap()
    const planner: RoutePlannerState = {
      ...actions,
      segments,
      waypoints: [
        { id: 'a', latlng: place(A), type: 'start' },
        { id: 'b', latlng: place(B), type: 'via' },
        { id: 'c', latlng: place(C), type: 'end' },
      ],
    }
    const mapRef = { current: map }
    const { result } = renderHook(() => useRouteEditor(mapRef, planner, true, 0, { onContextMenu }))
    return { ...mouse, editor: result }
  }

  /** The actions of the planner that have been called, with their arguments. */
  const done = () =>
    Object.entries(actions).flatMap(([name, action]) => (action.mock.calls as unknown[][]).map(args => [name, ...args]))

  it.each([
    ['a waypoint', B, [waypoint('b')]],
    ['a waypoint on a drawn line', B, [waypoint('b'), drawing]],
    ['a control point', SHAPE, [shapePoint, drawing]],
  ])('changes nothing on a click on %s, even with a small movement', (_, at, under) => {
    const { press } = setup()
    press(at, under)
    press(at, under, { to: [at[0] + 2, at[1] + 3] })
    expect(done()).toEqual([])
  })

  it('moves waypoints and control points from 5 pixels on', () => {
    const { press } = setup()
    press(B, [waypoint('b'), drawing], { to: [1203, 1004] })
    press(SHAPE, [shapePoint, drawing], { to: [1300, 1050] })
    expect(done()).toEqual([
      ['moveWaypoint', 'b', [1.004, 1.203]],
      ['updateControlPoint', drawnLeg, 1, [1.05, 1.3]],
    ])
  })

  it('inserts a point on a click on the line and has the way calculated', () => {
    const { press } = setup()
    press([1100, 1000], [way])
    expect(done()).toEqual([
      ['moveWaypoint', 'new', [1, 1.1]],
      ['insertWaypoint', 'a', [1, 1.1]],
    ])
  })

  it('inserts a control point on a click on a drawn line', () => {
    setup().press([1250, 1000], [drawing])
    expect(done()).toEqual([['insertControlPoint', drawnLeg, 0, [1, 1.25]]])
  })

  it.each([
    ['the right button', { ...RIGHT, to: [1110, 1010] }],
    ['the right button, which opens it at the release', { ...RIGHT, menuAt: 'release' as const }],
    ['Ctrl', { ...CTRL, to: [1110, 1010] }],
  ])('only opens the menu of a line with %s', (_, button) => {
    const { press } = setup()
    press([1100, 1000], [way], button)
    press([1250, 1000], [drawing], button)
    expect(done()).toEqual([])
    expect(popups).toHaveLength(2)
  })

  it('draws a way and puts a drawing on ways from the menu', () => {
    const { press } = setup()
    press([1100, 1000], [way], RIGHT)
    press([1250, 1000], [drawing], RIGHT)
    for (const popup of popups) popup.querySelector('button')!.click()
    expect(done()).toEqual([
      ['makeSegmentOffroad', { from: 'a', to: 'b' }],
      ['putSegmentOnWays', drawnLeg],
    ])
  })

  it('goes on dragging while another button is pressed and released', () => {
    const { press, release, fire } = setup()
    const during = () => {
      release(RIGHT)
      fire('contextmenu', SHAPE, RIGHT)
      expect(done()).toEqual([])
      fire('mousemove', [1300, 1060], {})
    }
    press(SHAPE, [shapePoint, drawing], { to: [1300, 1050], during })
    expect(done()).toEqual([['updateControlPoint', drawnLeg, 1, [1.06, 1.3]]])
    expect(popups).toHaveLength(0)
  })

  it.each([
    ['a waypoint', B, waypoint('b'), 'route-planner-waypoints-source'],
    ['a control point', SHAPE, shapePoint, 'route-planner-control-points-source'],
    ['a waypoint that was just inserted', [1100, 1000], way, 'route-planner-waypoints-source'],
  ])('puts %s back when the drag is cancelled, and ignores the release', (_, at, under, source) => {
    const { press, editor, drawn } = setup()
    const before = JSON.stringify(drawn.get(source))
    expect(editor.current.isDragging).toBe(false)
    expect(editor.current.cancelDrag()).toBe(false)
    const during = () => {
      expect(editor.current.isDragging).toBe(true)
      act(() => void expect(editor.current.cancelDrag()).toBe(true))
      expect(editor.current.isDragging).toBe(false)
      expect(JSON.stringify(drawn.get(source))).toBe(before)
    }
    press(at, [under], { to: [at[0], 1080], during })
    expect(done().filter(([name]) => name !== 'insertWaypoint')).toEqual([])
  })

  it.each([
    ['the map', [], 'addWaypoint'],
    ['a drawn line', [drawing], 'insertControlPoint'],
  ])('does not take the end of a cancelled drag for a click on %s', (_, clickedOn, onClick) => {
    const { press, editor } = setup()
    const during = () => act(() => void editor.current.cancelDrag())
    press([1100, 1000], [way], { to: [1300, 1080], during, clickedOn })
    expect(done().map(([name]) => name)).toEqual(['insertWaypoint'])
    press([1300, 1080], clickedOn)
    expect(done().map(([name]) => name)).toContain(onClick)
  })

  it('ends the drag at the last place when the button is released outside the map', () => {
    const { fire, release, press } = setup()
    press([1500, 1000], [waypoint('b')], { ...RIGHT })
    fire('mousedown', B, {})
    fire('mousemove', [1250, 1000], {})
    release()
    fire('mousemove', [1290, 1000], {})
    expect(done()).toEqual([['moveWaypoint', 'b', [1, 1.25]]])
  })

  it('ends the drag at the last place when the window loses the focus', () => {
    const { press, editor } = setup()
    const during = () => {
      act(() => void window.dispatchEvent(new Event('blur')))
      expect(editor.current.isDragging).toBe(false)
    }
    press(B, [waypoint('b')], { to: [1250, 1000], during })
    expect(done()).toEqual([['moveWaypoint', 'b', [1, 1.25]]])
  })

  it('cancels a drag while the map loads a new style', () => {
    const { press, editor, loseSources } = setup()
    const during = () => {
      loseSources()
      act(() => void expect(editor.current.cancelDrag()).toBe(true))
    }
    press(B, [waypoint('b')], { to: [1250, 1000], during })
    expect(done()).toEqual([])
  })

  it('prefers a waypoint to the control point below it', () => {
    const { press } = setup()
    const under = [waypoint('b'), shapePoint, drawing]
    press(B, under, { to: [1200, 1050] })
    press(B, under, RIGHT)
    expect(done()).toEqual([['moveWaypoint', 'b', [1.05, 1.2]]])
  })

  it('removes a control point close to a waypoint', () => {
    setup().press([B[0] + 15, B[1]], [shapePoint, drawing], RIGHT)
    expect(done()).toEqual([['removeControlPoint', drawnLeg, 1]])
  })

  it('adds a waypoint with a plain click only', () => {
    const { press, fire } = setup()
    press([1600, 1000], [])
    fire('click', [1700, 1000], CTRL)
    expect(done()).toEqual([['addWaypoint', [1, 1.6]]])
  })

  it.each([
    ['the right button', RIGHT],
    ['Ctrl', CTRL],
  ])('only removes a control point with %s', (_, button) => {
    setup().press(SHAPE, [shapePoint, drawing], { ...button, to: [1310, 1010] })
    expect(done()).toEqual([['removeControlPoint', drawnLeg, 1]])
    expect(popups).toHaveLength(0)
  })

  it('only opens the menu of a waypoint with the right button', () => {
    setup().press(B, [waypoint('b'), way, drawing], { ...RIGHT, to: [1210, 1010] })
    expect(done()).toEqual([])
    expect(onContextMenu).toHaveBeenCalledExactlyOnceWith({ waypointId: 'b', screenX: 1200, screenY: 1000 })
  })

  it('offers no handles where the waypoints lie', () => {
    const { features } = buildControlPointGeoJSON(segments)
    expect(features.map(feature => feature.properties)).toEqual([shapePoint.properties])
  })
})
