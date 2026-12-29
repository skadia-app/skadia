import { act, renderHook } from '@testing-library/react'
import * as maplibregl from '@/lib/maplibre'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RouteSegment } from '@/api/routes'
import { DRAG_TOLERANCE_PX } from '@/lib/mapPointDrag'
import { buildControlPointGeoJSON, useRouteEditor, type RoutePlannerState } from '../useRouteEditor'

vi.mock('maplibre-gl', async importOriginal => {
  const { Point, LngLat } = await importOriginal<typeof maplibregl>()
  class Popup {
    setLngLat = () => this
    setDOMContent = (content: HTMLElement) => {
      popups.push(content)
      return this
    }
    addTo = () => this
    remove = () => {}
  }
  return { Popup, Point, LngLat, default: { Popup, Point, LngLat } }
})
const popups = vi.hoisted((): HTMLElement[] => [])

type Handler = (event: unknown) => void
type Button = { button?: number; buttons?: number; ctrlKey?: boolean }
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
    off: (event: string, layer: string | Handler, handler = layer) => {
      const index = handlers.findIndex(entry => entry.event === event && entry.handler === handler)
      if (index >= 0) handlers.splice(index, 1)
    },
    isStyleLoaded: () => true,
    getCanvas: () => canvas,
    getCanvasContainer: () => canvas,
    getSource: (id: string) => ({ setData: (data: GeoJSON.FeatureCollection) => drawn.set(id, data) }),
    getLayer: () => ({}),
    project: (place: maplibregl.LngLatLike) => {
      const { lng, lat } = maplibregl.LngLat.convert(place)
      return new maplibregl.Point(lng * 1000, lat * 1000)
    },
    unproject: ({ x, y }: maplibregl.Point) => ({ lng: x / 1000, lat: y / 1000 }),
  }
  let hits: Hit[] = []
  known.queryRenderedFeatures = (_: unknown, { layers }: { layers: string[] }) =>
    hits.filter(hit => layers.includes(hit.layer))
  const map = new Proxy(known, { get: (target, name: string) => (target[name] ??= vi.fn()) })

  // Every press comes long after the one before.
  let time = 0
  const later = () => {
    time += 5000
    return time
  }
  const fire = (event: string, [x, y]: number[], originalEvent: object) => {
    const e = {
      point: new maplibregl.Point(x, y),
      lngLat: { lng: x / 1000, lat: y / 1000 },
      originalEvent: {
        button: 0,
        buttons: 0,
        ctrlKey: false,
        clientX: x,
        clientY: y,
        timeStamp: later(),
        cancelable: true,
        preventDefault: vi.fn(),
        ...originalEvent,
      },
      preventDefault: vi.fn(),
    }
    for (const { event: name, layer, handler } of handlers) {
      if (name !== event) continue
      const features = hits.filter(hit => hit.layer === layer)
      if (layer === null || features.length > 0) act(() => handler({ ...e, features }))
    }
  }
  const move = ([clientX, clientY]: number[]) =>
    act(() => void window.dispatchEvent(new MouseEvent('mousemove', { clientX, clientY, buttons: 1 })))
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
    if (to !== at) move(to)
    during?.()
    fire('mouseup', to, originalEvent)
    release(originalEvent)
    if (isMenu && menuAt === 'release') fire('contextmenu', to, originalEvent)
    hits = clickedOn ?? hits
    const isClick = clickedOn || Math.hypot(to[0] - at[0], to[1] - at[1]) < DRAG_TOLERANCE_PX
    if (!isMenu && isClick) fire('click', to, originalEvent)
  }
  /**
   * A finger that moves over these features, or rests on them. Without a
   * movement, the browser reports a click unless the page prevents it.
   */
  const swipe = (
    at: number[],
    under: Hit[],
    to = at,
    { restMs = 100, during, mouseEvents }: { restMs?: number; during?: () => void; mouseEvents?: boolean } = {},
  ) => {
    hits = under
    const finger = ([clientX, clientY]: number[]) => ({ targetTouches: [{ identifier: 1, clientX, clientY }] })
    fire('touchstart', at, finger(at))
    if (to !== at) fire('touchmove', to, finger(to))
    during?.()
    const timeStamp = time + restMs
    const preventDefault = vi.fn()
    const [clientX, clientY] = to
    fire('touchend', to, { targetTouches: [], changedTouches: [{ clientX, clientY }], timeStamp, preventDefault })
    if (to !== at || preventDefault.mock.calls.length) return
    if (mouseEvents) {
      fire('mousedown', to, { timeStamp })
      fire('mouseup', to, { timeStamp })
      release()
    }
    fire('click', to, { timeStamp })
  }
  /** A new style of the map drops what the editor has added. */
  const loseSources = () => {
    known.getSource = () => undefined
  }
  const listeners = () => handlers.length
  return {
    map: map as unknown as maplibregl.Map,
    press,
    move,
    release,
    fire,
    swipe,
    drawn,
    canvas,
    loseSources,
    listeners,
  }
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
  layer: 'route-planner-line-hit',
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
    insertWaypoint: vi.fn(),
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

  function setup(changes: Partial<RoutePlannerState> = {}) {
    const { map, ...mouse } = createMap()
    const planner: RoutePlannerState = {
      ...actions,
      segments,
      waypoints: [
        { id: 'a', latlng: place(A), type: 'start' },
        { id: 'b', latlng: place(B), type: 'via' },
        { id: 'c', latlng: place(C), type: 'end' },
      ],
      ...changes,
    }
    const mapRef = { current: map }
    const initialProps = { planner, active: true, styleVersion: 0, paused: false }
    const { result, rerender, unmount } = renderHook(
      props =>
        useRouteEditor(mapRef, props.planner, props.active, props.styleVersion, {
          onContextMenu,
          paused: props.paused,
        }),
      { initialProps },
    )
    const update = (props: Partial<typeof initialProps>) => rerender({ ...initialProps, ...props })
    return { ...mouse, map, editor: result, planner, update, unmount }
  }

  /** The actions of the planner that have been called, with their arguments. */
  const done = () =>
    Object.entries(actions).flatMap(([name, action]) => (action.mock.calls as unknown[][]).map(args => [name, ...args]))

  it('reports the whole press, including the time before a drag or long press', () => {
    const { editor, press, swipe } = setup()
    const during = () => expect(editor.current).toMatchObject({ isPressed: true, isDragging: false })
    press(B, [waypoint('b')], { during })
    expect(editor.current.isPressed).toBe(false)
    swipe(SHAPE, [shapePoint], SHAPE, { during })
    expect(editor.current.isPressed).toBe(false)
    press(B, [waypoint('b')], { to: C, during: () => expect(editor.current.isPressed).toBe(true) })
    expect(editor.current.isPressed).toBe(false)
  })

  it('ignores a press released after the other tool closed, until a fresh map press', () => {
    const { press, update } = setup()
    const at = [1600, 1000]
    update({ paused: true })
    press(at, [], { during: () => update({ paused: false }) })
    expect(done()).toEqual([])
    press(at, [])
    expect(done()).toEqual([['addWaypoint', place(at)]])
  })

  it.each([true, false])(
    'ignores the end of a touch from the other tool (compatibility mouse events: %s)',
    mouseEvents => {
      const { swipe, update } = setup()
      const at = [1100, 1000]
      update({ paused: true })
      swipe(at, [way], at, { mouseEvents, during: () => update({ paused: false }) })
      expect(done()).toEqual([])
      swipe(at, [way], at, { mouseEvents })
      expect(done()).toEqual([['insertWaypoint', 'a', place(at)]])
    },
  )

  it('ignores a context menu released across a tool change but accepts a new right click', () => {
    const { press, update } = setup()
    update({ paused: true })
    press(SHAPE, [shapePoint], { ...RIGHT, menuAt: 'release', during: () => update({ paused: false }) })
    expect(done()).toEqual([])
    press(SHAPE, [shapePoint], RIGHT)
    expect(done()).toEqual([['removeControlPoint', drawnLeg, 1]])
  })

  it('keeps drawing a paused draft across style changes and leaves all gestures to the other tool', () => {
    const { map, press, swipe, update, canvas, drawn, listeners } = setup()
    press([1100, 1000], [way], RIGHT)
    expect(popups).toHaveLength(1)
    update({ paused: true })
    expect(map.removeLayer).not.toHaveBeenCalled()
    expect(listeners()).toBe(0)
    drawn.clear()
    update({ paused: true, styleVersion: 2 })
    expect(drawn.get('route-planner-waypoints-source')?.features).toHaveLength(3)
    expect(drawn.get('route-planner-source')?.features).toHaveLength(2)
    popups[0].querySelector('button')!.click()
    press([1100, 1000], [way], RIGHT)
    press([1100, 1000], [way])
    press([1500, 1500], [])
    press(B, [waypoint('b')], { to: C })
    swipe(SHAPE, [shapePoint], SHAPE, { restMs: 600 })
    swipe(B, [waypoint('b')], C)
    expect(canvas.style.cursor).toBe('')
    expect(popups).toHaveLength(1)
    expect(done()).toEqual([])
    update({ paused: false, styleVersion: 2 })
    press([1100, 1000], [way])
    expect(done()).toEqual([['insertWaypoint', 'a', [1, 1.1]]])
  })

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
    expect(done()).toEqual([['insertWaypoint', 'a', [1, 1.1]]])
  })

  it('takes a new point out of the line and inserts it where it is dropped', () => {
    const { press, drawn } = setup()
    const pointsIn = (source: string) => drawn.get(`route-planner-${source}-source`)!.features.map(f => f.geometry)
    const during = () => {
      expect(done()).toEqual([])
      expect(pointsIn('waypoints')).toHaveLength(4)
      expect(pointsIn('waypoints')[1]).toEqual({ type: 'Point', coordinates: [1.12, 1.05] })
      const [first, second] = pointsIn('calculating') as GeoJSON.LineString[]
      expect([first.coordinates, second.coordinates]).toEqual([
        [
          [1, 1],
          [1.12, 1.05],
        ],
        [
          [1.12, 1.05],
          [1.2, 1],
        ],
      ])
      // The way that it divides is gone.
      expect(drawn.get('route-planner-source')!.features).toHaveLength(1)
    }
    press([1100, 1000], [way], { to: [1120, 1050], during })
    expect(done()).toEqual([['insertWaypoint', 'a', [1.05, 1.12]]])
  })

  it('hides the highlight of the way that a new point divides', () => {
    const sub_segments = [{ from_idx: 0, to_idx: 1, highway: 'path' }] as RouteSegment['sub_segments']
    const { press, drawn } = setup({
      segments: [{ ...segments[0], sub_segments }, segments[1]],
      highlightedType: { kind: 'highway', key: 'path' },
    })
    const highlighted = () => drawn.get('route-planner-highlight-source')!.features
    expect(highlighted()).toHaveLength(1)
    press([1100, 1000], [way], { to: [1120, 1050], during: () => expect(highlighted()).toHaveLength(0) })
  })

  it('does nothing on a line whose leg is gone', () => {
    const old = { ...way, properties: { mode: 'routed', segment_from: 'a', segment_to: 'c' } }
    const { press, swipe } = setup()
    press([1100, 1000], [old])
    press([1100, 1000], [old], { to: [1120, 1050] })
    swipe([1100, 1000], [old])
    expect(done()).toEqual([])
  })

  it('keeps a dragged point below the pointer when a calculation arrives or the map gets a new style', () => {
    const { press, drawn, planner, update } = setup()
    const shown = () => {
      const { geometry } = drawn.get('route-planner-waypoints-source')!.features[1]
      return (geometry as GeoJSON.Point).coordinates
    }
    const during = () => {
      expect(shown()).toEqual([1.25, 1])
      const calculated = { ...planner, segments: [...segments], waypoints: [...planner.waypoints] }
      update({ planner: calculated })
      expect(shown()).toEqual([1.25, 1])
      drawn.clear()
      update({ planner: calculated, styleVersion: 1 })
      expect(shown()).toEqual([1.25, 1])
    }
    press(B, [waypoint('b')], { to: [1250, 1000], during })
    expect(done()).toEqual([['moveWaypoint', 'b', [1, 1.25]]])
  })

  it('shows a control point while it is dragged', () => {
    const { press, drawn } = setup()
    const during = () => {
      const [{ geometry }] = drawn.get('route-planner-control-points-source')!.features
      expect(geometry).toEqual({ type: 'Point', coordinates: [1.3, 1.05] })
    }
    press(SHAPE, [shapePoint, drawing], { to: [1300, 1050], during })
  })

  it.each(['closed', 'removed'])('ends a drag and leaves the map alone when the planner is %s', how => {
    const { press, listeners, update, unmount } = setup()
    press(B, [waypoint('b')], {
      to: [1250, 1000],
      during: () => (how === 'closed' ? update({ active: false }) : unmount()),
    })
    expect(done()).toEqual([])
    expect(listeners()).toBe(0)
  })

  it('moves the map with the mouse beside a waypoint', () => {
    setup().press([B[0] - 15, B[1]], [way], { to: [1150, 1050] })
    expect(done()).toEqual([])
  })

  it('keeps the cursor of a drag over other points', () => {
    const { press, fire, canvas } = setup()
    fire('mouseenter', B, {})
    const during = () => {
      expect(canvas.style.cursor).toBe('grabbing')
      fire('mouseenter', C, {})
      fire('mouseleave', C, {})
      expect(canvas.style.cursor).toBe('grabbing')
    }
    press(B, [waypoint('b')], { to: [1250, 1000], during })
    expect(canvas.style.cursor).toBe('crosshair')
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

  it.each([
    ['is pressed', { button: 2, buttons: 3 }],
    ['is pressed together with Ctrl', { button: 2, buttons: 3, ctrlKey: true }],
    ['is released', { button: 2, buttons: 0 }],
  ])('puts the point back when another button is pressed, and opens no menu when it %s', (_, menuEvent) => {
    const { press, fire } = setup()
    const during = () => {
      fire('mousedown', SHAPE, { button: 2, buttons: 3 })
      fire('contextmenu', SHAPE, menuEvent)
    }
    press(SHAPE, [shapePoint, drawing], { to: [1300, 1050], during })
    expect(done()).toEqual([])
    expect(popups).toHaveLength(0)
  })

  it.each([
    ['a waypoint', B, waypoint('b'), 'route-planner-waypoints-source'],
    ['a control point', SHAPE, shapePoint, 'route-planner-control-points-source'],
    ['a new waypoint', [1100, 1000], way, 'route-planner-waypoints-source'],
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
    expect(done()).toEqual([])
  })

  it.each([
    ['the map', [], 'addWaypoint'],
    ['a drawn line', [drawing], 'insertControlPoint'],
  ])('does not take the end of a cancelled drag for a click on %s', (_, clickedOn, onClick) => {
    const { press, editor } = setup()
    const during = () => act(() => void editor.current.cancelDrag())
    press([1100, 1000], [way], { to: [1300, 1080], during, clickedOn })
    expect(done()).toEqual([])
    press([1300, 1080], clickedOn)
    expect(done().map(([name]) => name)).toContain(onClick)
  })

  it('ends the drag at the last place when the button is released outside the map', () => {
    const { fire, move, release, press } = setup()
    press([1500, 1000], [waypoint('b')], { ...RIGHT })
    fire('mousedown', B, {})
    move([1250, 1000])
    release()
    move([1290, 1000])
    expect(done()).toEqual([['moveWaypoint', 'b', [1, 1.25]]])
  })

  it('puts the point back when the window loses the focus', () => {
    const { press, editor } = setup()
    const during = () => {
      act(() => void window.dispatchEvent(new Event('blur')))
      expect(editor.current.isDragging).toBe(false)
    }
    press(B, [waypoint('b')], { to: [1250, 1000], during })
    expect(done()).toEqual([])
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

  describe('with a finger', () => {
    it('drags waypoints and control points, also from close by', () => {
      const { swipe } = setup()
      swipe([B[0] + 12, B[1]], [waypoint('b'), way], [1262, 1000])
      swipe(SHAPE, [shapePoint, drawing], [1300, 1050])
      expect(done()).toEqual([
        ['moveWaypoint', 'b', [1, 1.25]],
        ['updateControlPoint', drawnLeg, 1, [1.05, 1.3]],
      ])
    })

    it('takes the closest of several points', () => {
      setup().swipe([1295, 1000], [waypoint('c'), waypoint('b'), shapePoint], [1295, 1050])
      expect(done()).toEqual([['updateControlPoint', drawnLeg, 1, [1.05, 1.3]]])
    })

    it('moves the map on a line and inserts a point with a tap', () => {
      const { swipe } = setup()
      swipe([1100, 1000], [way], [1100, 1100])
      expect(done()).toEqual([])
      swipe([1100, 1000], [way])
      swipe([1250, 1000], [drawing])
      swipe([1600, 1000], [])
      swipe(B, [waypoint('b')])
      expect(done()).toEqual([
        ['addWaypoint', [1, 1.6]],
        ['insertWaypoint', 'a', [1, 1.1]],
        ['insertControlPoint', drawnLeg, 0, [1, 1.25]],
      ])
    })

    it('opens the menu of a waypoint and removes a control point when it rests there', () => {
      const { swipe } = setup()
      swipe(B, [waypoint('b')], B, { restMs: 600 })
      expect(onContextMenu).toHaveBeenCalledExactlyOnceWith({ waypointId: 'b', screenX: 1200, screenY: 1000 })
      expect(done()).toEqual([])
      swipe(SHAPE, [shapePoint, drawing], SHAPE, { restMs: 600 })
      expect(done()).toEqual([['removeControlPoint', drawnLeg, 1]])
    })

    it('can still drag a point after a rest', () => {
      setup().swipe(SHAPE, [shapePoint, drawing], [1300, 1050], { restMs: 2000 })
      expect(done()).toEqual([['updateControlPoint', drawnLeg, 1, [1.05, 1.3]]])
    })

    it('keeps the menu of a line open when it leaves the map', () => {
      const { swipe, fire } = setup()
      const during = () => fire('contextmenu', [1100, 1000], { button: 0, buttons: 0 })
      swipe([1100, 1000], [way], [1100, 1000], { restMs: 600, during })
      expect(popups).toHaveLength(1)
      expect(done()).toEqual([])
      swipe([1100, 1000], [way])
      expect(done()).toEqual([['insertWaypoint', 'a', [1, 1.1]]])
    })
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

  it('splits the original at its vertex in the visible world copy with mouse and touch', () => {
    const original = {
      ...leg('a', 'b', 'routed', [
        [179000, 1000],
        [-179800, 1000],
        [-179000, 1000],
      ]),
      gpx_original: true,
    }
    const { press, swipe } = setup({
      segments: [original],
      waypoints: [
        { id: 'a', type: 'start', latlng: [1, 179] },
        { id: 'b', type: 'end', latlng: [1, -179] },
      ],
    })
    press([180204, 1000], [way])
    swipe([180200, 1000], [way])
    press([181008, 1000], [way])
    expect(done()).toEqual([
      ['insertWaypoint', 'a', [1, expect.closeTo(-179.796, 9)], { vertexIndex: 1 }],
      ['insertWaypoint', 'a', [1, expect.closeTo(-179.8, 9)], { vertexIndex: 1 }],
    ])
  })

  it('drags a nearby waypoint in the visible copy and normalizes new and moved points', () => {
    const { swipe, press } = setup({ waypoints: [{ id: 'b', type: 'start', latlng: [1, -179.8] }], segments: [] })
    swipe([180212, 1000], [waypoint('b')], [180262, 1000])
    press([180500, 1000], [])
    expect(done()).toEqual([
      ['addWaypoint', [1, -179.5]],
      ['moveWaypoint', 'b', [1, -179.75]],
    ])
  })

  it('inserts a control point on the correct side of the crossing', () => {
    const { press } = setup({
      segments: [
        leg('b', 'c', 'offroad', [
          [179000, 1000],
          [-179800, 1000],
          [-179000, 1000],
        ]),
      ],
    })
    press([180500, 1000], [drawing])
    expect(done()).toEqual([['insertControlPoint', drawnLeg, 1, [1, -179.5]]])
  })

  it('passes the interior vertex index when clicking on an original GPX vertex and omits it off-vertex', () => {
    const originalLeg: RouteSegment = {
      ...leg('a', 'b', 'routed', [A, [1100, 1000], B]),
      gpx_original: true,
    }
    const { press } = setup({ segments: [originalLeg, segments[1]] })
    press([1104, 1000], [way])
    press([1050, 1000], [way])
    expect(done()).toEqual([
      ['insertWaypoint', 'a', [1, 1.104], { vertexIndex: 1 }],
      ['insertWaypoint', 'a', [1, 1.05]],
    ])
  })

  it('highlights explicit protected GPX lines on the highlight source', () => {
    const line: GeoJSON.Position[] = [
      [1, 1],
      [1.2, 1],
    ]
    const { drawn } = setup({ highlightedLines: [line] })
    const feature = drawn.get('route-planner-highlight-source')?.features[0]
    expect(feature?.geometry).toEqual({ type: 'LineString', coordinates: line })
  })
})
