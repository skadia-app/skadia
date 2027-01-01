import { describe, expect, it } from 'vitest'
import type * as maplibregl from '@/lib/maplibre'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'
import { createHitTest, hitRadius, type LatestDrawing } from './drawingHits'
import { connectPoints, MAX_LINE_POINTS, replaceStretch, type DrawnPoint, type FixedEnds } from './drawnLine'
import { beginStroke, extendStroke } from './freehandStroke'
import { planRedraw, type RedrawProblem } from './redrawnStretch'

type Px = [x: number, y: number]

/** How a map that is not seen from above shows a place, and the other way around. */
interface View {
  show: (flat: Px) => Px
  flat: (shown: Px) => Px
}
const FROM_ABOVE: View = { show: at => at, flat: at => at }
/** About the middle of a map that is tilted by 60 degrees. */
const TILTED: View = { show: ([x, y]) => [x, y / 2], flat: ([x, y]) => [x, y * 2] }

/** Places are pixels of a map seen from above, counted from its middle. */
function screenOf(zoom: number, [lng, lat]: Px = [12, 47], view = FROM_ABOVE) {
  // The map shows a zoom level with tiles of 512 pixels, the world map functions count in 256.
  const origin = { x: lngToWorldX(lng, zoom + 1), y: latToWorldY(lat, zoom + 1) }
  const at = ([x, y]: Px) => ({
    lng: worldXToLng(origin.x + x, zoom + 1),
    lat: worldYToLat(origin.y + y, zoom + 1),
  })
  const toPx = ([lng, lat]: number[]): Px => [
    lngToWorldX(lng, zoom + 1) - origin.x,
    latToWorldY(lat, zoom + 1) - origin.y,
  ]
  const map = {
    project: (at: number[]) => {
      const [x, y] = view.show(toPx(at))
      return { x, y }
    },
    unproject: (p: Px | { x: number; y: number }) => at(view.flat(Array.isArray(p) ? p : [p.x, p.y])),
  } as unknown as maplibregl.Map
  const pointer = (flat: Px) => {
    const [x, y] = view.show(flat)
    return { x, y } as maplibregl.Point
  }
  return { at, toPx, map, pointer }
}
type Screen = ReturnType<typeof screenOf>

const ZOOM = 15
const SCREEN = screenOf(ZOOM)

interface Options {
  touch?: boolean
  fixed?: [from: Px, to?: Px]
  /** The fixed ends belong to a longer loop. */
  isLoop?: boolean
  /** Points from a stroke are not shown. */
  freehand?: boolean
  screen?: Screen
}

const lineOf = (places: Px[], { freehand, screen = SCREEN }: Options = {}) =>
  places.map((place, i): DrawnPoint => ({ id: i + 1, ...screen.at(place), ...(freehand && { freehand: true }) }))

/** More positions than corners, like a real pointer. */
const way = (corners: Px[]): Px[] =>
  corners.flatMap((b, i) => {
    if (i === 0) return [b]
    const a = corners[i - 1]
    const steps = Math.max(1, Math.round(Math.hypot(b[0] - a[0], b[1] - a[1]) / 3))
    return Array.from({ length: steps }, (_, n): Px => {
      const t = (n + 1) / steps
      return [a[0] + t * (b[0] - a[0]), a[1] + t * (b[1] - a[1])]
    })
  })

/** Draws a stroke over a line. Returns the corners of the new line in whole pixels, or why it stays as it is. */
function redraw(line: DrawnPoint[], corners: Px[], options: Options = {}) {
  const { touch = false, screen = SCREEN } = options
  const fixed = options.fixed?.map(place => {
    const { lng, lat } = screen.at(place!)
    return [lng, lat]
  })
  const ends = fixed && ({ from: fixed[0], to: fixed[1], isLoop: options.isLoop } as FixedEnds)
  const path = connectPoints(line, ends)
  const drawing = { line, path, fixed: ends, tool: 'freehand', selected: null }
  const { stretchEndAt } = createHitTest(screen.map, { current: drawing } as unknown as LatestDrawing)
  const places = way(corners)
  const start = stretchEndAt(screen.pointer(places[0]), touch)
  if (!start || start === 'severalParts') return { problem: `start: ${start}` }
  const stroke = beginStroke(screen.at(places[0]), ZOOM, null)
  for (const place of places.slice(1)) extendStroke(stroke, screen.at(place), ZOOM)
  const end = stretchEndAt(screen.pointer(places.at(-1)!), touch, start)
  if (!end || end === 'severalParts') return { problem: `end: ${end}` }
  const plan = planRedraw({ path, fixed: ends }, start, end, stroke, hitRadius(touch))
  if (typeof plan === 'string') return { problem: plan satisfies RedrawProblem }
  let id = 1000
  const next = replaceStretch(line, plan, () => ++id)
  const px = (coords: number[][]) => coords.map(c => screen.toPx(c).map(v => Math.round(v) + 0))
  return {
    line: next,
    corners: px(connectPoints(next, ends).mapCoords),
    dropped: px(plan.dropped.map(({ lng, lat }) => [lng, lat])),
    drawn: px(plan.drawn.map(({ lng, lat }) => [lng, lat])),
  }
}

const straight = lineOf([
  [0, 0],
  [400, 0],
])
const bump: Px[] = [
  [100, 0],
  [100, 80],
  [300, 80],
  [300, 0],
]
const lengthOf = (corners: number[][]) =>
  corners.slice(1).reduce((sum, [x, y], i) => sum + Math.hypot(x - corners[i][0], y - corners[i][1]), 0)

describe('a stroke from one place of the line to another', () => {
  it.each([
    ['forwards', bump],
    ['backwards', [...bump].reverse()],
  ])('replaces what lies between, drawn %s', (_, stroke) => {
    const { line, corners, dropped } = redraw(straight, stroke)
    expect(corners).toEqual([[0, 0], ...bump, [400, 0]])
    expect(dropped).toEqual([
      [100, 0],
      [300, 0],
    ])
    expect(line!.map(p => p.id).filter(id => id < 1000)).toEqual([1, 2])
    expect(line!.slice(1, -1).every(p => p.freehand)).toBe(true)
  })

  it('drops the points between and keeps the others exactly', () => {
    const line = lineOf([
      [0, 0],
      [100, 0],
      [200, 50],
      [300, 0],
      [400, 0],
    ])
    const result = redraw(line, [
      [50, 0],
      [200, -60],
      [350, 0],
    ])
    expect(result.line!.filter(p => p.id < 1000)).toEqual([line[0], line[4]])
    expect(result.dropped).toEqual([
      [50, 0],
      [100, 0],
      [200, 50],
      [300, 0],
      [350, 0],
    ])
  })

  it('joins a visible point nearby and adds none there', () => {
    const line = lineOf([
      [0, 0],
      [100, 0],
      [300, 0],
      [400, 0],
    ])
    const stroke: Px[] = [
      [106, 4],
      [200, 90],
      [293, -3],
    ]
    const { line: next, corners } = redraw(line, stroke)
    expect(next!.filter(p => p.id < 1000).map(p => p.id)).toEqual([1, 2, 3, 4])
    expect(corners).toContainEqual([100, 0])
    expect(corners).toContainEqual([300, 0])
    // Nobody can see the points of a stroke, so that the closest place counts.
    const unseen = redraw(
      lineOf(
        [
          [0, 0],
          [100, 0],
          [300, 0],
          [400, 0],
        ],
        { freehand: true },
      ),
      stroke,
    )
    expect(unseen.corners).toContainEqual([106, 0])
  })

  it('leaves start and finish where they are, without a rest beside them', () => {
    const { line, corners } = redraw(straight, [
      [7, 3],
      [200, 100],
      [394, -5],
    ])
    expect([line![0], line!.at(-1)]).toEqual([straight[0], straight[1]])
    expect(corners![1][1]).toBeGreaterThan(10)
    expect(corners!.at(-2)![1]).toBeGreaterThan(10)
  })

  it.each<[string, Px[], boolean]>([
    [
      'near both ends of the stroke',
      [
        [80, 0],
        [100, 20],
      ],
      true,
    ],
    [
      'near its beginning',
      [
        [91, 0],
        [100, 30],
      ],
      false,
    ],
    [
      'near its end',
      [
        [70, 0],
        [100, 9],
      ],
      false,
    ],
  ])('cuts off a corner %s', (_, stroke, touch) => {
    const corner = lineOf([
      [0, 0],
      [100, 0],
      [100, 100],
    ])
    for (const drawn of [stroke, [...stroke].reverse()]) {
      const { line, corners } = redraw(corner, drawn, { touch })
      expect(line!.map(p => p.id < 1000)).toEqual([true, false, false, true])
      expect(corners).toEqual([[0, 0], ...stroke, [100, 100]])
    }
  })

  it('leaves no rest at start and finish either when another point is closer', () => {
    const line = lineOf([
      [0, 0],
      [12, 0],
      [388, 0],
      [400, 0],
    ])
    const middle: Px[] = [
      [100, 80],
      [300, 80],
    ]
    for (const stroke of [
      [[7, 0], ...middle, [393, 0]],
      [[393, 0], ...[...middle].reverse(), [7, 0]],
    ] as Px[][]) {
      const { corners } = redraw(line, stroke)
      expect(corners!.filter(([, y]) => y === 0)).toEqual([
        [0, 0],
        [400, 0],
      ])
      expect(corners).toEqual(expect.arrayContaining(middle))
    }
  })

  it('replaces a part of one straight line', () => {
    const stroke: Px[] = [
      [150, 0],
      [200, -40],
      [250, 0],
    ]
    expect(redraw(straight, [...stroke].reverse()).corners).toEqual([[0, 0], ...stroke, [400, 0]])
  })
})

describe('a place that the line passes several times', () => {
  const hairpin = lineOf([
    [0, 0],
    [300, 0],
    [300, 15],
    [0, 15],
  ])
  const crossing = lineOf([
    [0, 0],
    [300, 0],
    [300, 200],
    [200, 200],
    [200, -100],
  ])
  const thereAndBack = lineOf([
    [0, 0],
    [300, 0],
    [0, 0.5],
  ])

  it.each([
    ['two sides of a hairpin bend', hairpin, [100, 7] as Px, [300, 7] as Px],
    ['a crossing', crossing, [200, 2] as Px, [100, 0] as Px],
    ['the way back over the way there', thereAndBack, [100, 0] as Px, [290, 0] as Px],
  ])('changes nothing: %s', (_, line, several, single) => {
    const beside: Px = [150, -60]
    expect(redraw(line, [several, beside, single]).problem).toBe('start: severalParts')
    expect(redraw(line, [single, beside, several]).problem).toBe('end: severalParts')
  })

  it('works for one side of the bend once the other one is out of reach', () => {
    const { corners } = redraw(hairpin, [
      [100, -2],
      [150, -60],
      [200, -2],
    ])
    expect(corners!.slice(-3)).toEqual([
      [300, 0],
      [300, 15],
      [0, 15],
    ])
  })

  it('does not trust an edge that goes on behind the viewer of a tilted map', () => {
    // The map library shows such places somewhere at the lower edge.
    const view: View = { show: at => (at[1] > 1000 ? [0, 1000] : at), flat: at => at }
    const line = lineOf([
      [0, 0],
      [2000, 2000],
    ])
    const stroke: Px[] = [
      [0, 500],
      [100, 500],
      [0, 600],
    ]
    expect(redraw(line, stroke, { screen: screenOf(ZOOM, [12, 47], view) }).problem).toBe('start: null')
  })

  it('needs the line within reach at both ends, and a line', () => {
    expect(
      redraw(straight, [
        [200, 11],
        [200, 60],
        [300, 0],
      ]).problem,
    ).toBe('start: null')
    expect(
      redraw(straight, [
        [200, 0],
        [200, 60],
        [300, 11],
      ]).problem,
    ).toBe('end: null')
    expect(
      redraw(lineOf([[0, 0]]), [
        [0, 0],
        [50, 50],
        [0, 0],
      ]).problem,
    ).toBe('start: null')
  })
})

describe('a loop', () => {
  const corners: Px[] = [
    [0, 0],
    [400, 0],
    [400, 400],
    [0, 400],
    [0, 0],
  ]
  const closed = lineOf(corners)
  const almostClosed = lineOf([...corners.slice(0, 4), [0, 40]])

  it.each([
    [
      'cuts off the corner at the start',
      [
        [60, 0],
        [0, 60],
      ],
    ],
    [
      'passes 35 pixels beside the start',
      [
        [120, 0],
        [35, 35],
        [0, 120],
      ],
    ],
    [
      'passes 15 pixels beside the start',
      [
        [120, 0],
        [15, 15],
        [0, 120],
      ],
    ],
    [
      'passes the start itself',
      [
        [120, 0],
        [0, 0],
        [0, 120],
      ],
    ],
    [
      'takes the long way round',
      [
        [400, 380],
        [-15, 415],
        [-15, -15],
        [380, 0],
      ],
    ],
  ] as [string, Px[]][])('stays as it is when the stroke %s', (_, stroke) => {
    for (const line of [closed, almostClosed])
      for (const drawn of [stroke, [...stroke].reverse()]) expect(redraw(line, drawn).problem).toBe('aroundLoop')
  })

  it('can be redrawn piece by piece on its other sides', () => {
    for (const line of [closed, almostClosed]) {
      const result = redraw(line, [
        [400, 100],
        [340, 200],
        [400, 300],
      ])
      expect(result.dropped).toEqual([
        [400, 100],
        [400, 300],
      ])
    }
  })

  it('is ambiguous at its start', () => {
    expect(
      redraw(closed, [
        [2, 2],
        [60, 60],
        [200, 0],
      ]).problem,
    ).toBe('start: severalParts')
  })
})

describe('a stroke that returns to where it began', () => {
  const round: Px[] = [
    [200, 0],
    [260, -60],
    [200, -120],
    [140, -60],
    [200, 0],
  ]

  it.each([
    ['one way', round],
    ['the other way', [...round].reverse()],
  ])('is added as it was drawn, %s round', (_, stroke) => {
    const { corners, dropped } = redraw(straight, stroke)
    expect(corners).toEqual([[0, 0], ...stroke, [400, 0]])
    expect(dropped).toEqual([])
  })

  it.each<[string, Px, number[]]>([
    ['a point', [100, 0], [1, 2, 3]],
    ['the start', [0, 0], [1, 2, 3]],
    ['the finish', [200, 0], [1, 2, 3]],
  ])('passes %s twice and keeps every point', (_, place, ids) => {
    const line = lineOf([
      [0, 0],
      [100, 0],
      [200, 0],
    ])
    const stroke = round.map(([x, y]): Px => [x - 200 + place[0], y])
    const result = redraw(line, stroke)
    expect(result.line!.map(p => p.id).filter(id => id < 1000)).toEqual(ids)
    expect(result.line![0].id).toBe(1)
    expect(result.line!.at(-1)!.id).toBe(3)
    expect(result.corners!.filter(([x, y]) => x === place[0] && y === place[1])).toHaveLength(2)
    expect(lengthOf(result.corners!)).toBeCloseTo(200 + lengthOf(stroke), -1)
  })

  it('goes along the line and back without leaving it', () => {
    const { corners, dropped } = redraw(straight, [
      [198, 0],
      [260, 0],
      [202, 0],
    ])
    expect(dropped).toEqual([])
    expect(corners!.every(([, y]) => y === 0)).toBe(true)
    expect(lengthOf(corners!)).toBeCloseTo(400 + 2 * 62, 0)
  })

  it('keeps its direction on a tilted map, where the same pixels are a longer way', () => {
    const screen = screenOf(ZOOM, [12, 47], TILTED)
    const line = lineOf([
      [0, 0],
      [0, 400],
    ])
    // Released 8 pixels on the screen before the beginning.
    const stroke: Px[] = [
      [0, 200],
      [60, 260],
      [0, 184],
    ]
    const { corners, dropped } = redraw(line, stroke, { screen })
    expect(dropped).toEqual([])
    expect(corners!.slice(0, 3)).toEqual([
      [0, 0],
      [0, 200],
      [60, 260],
    ])
    expect(corners!.slice(-2)).toEqual([
      [0, 200],
      [0, 400],
    ])
  })

  it('keeps its direction wherever the pointer is released within reach of a point', () => {
    const line = lineOf([
      [0, 0],
      [100, 0],
      [300, 0],
    ])
    for (const [from, to] of [
      [111, 109],
      [113, 112],
      [98, 104],
      [104, 98],
    ]) {
      const { corners, line: next } = redraw(line, [
        [from, 0],
        [170, -60],
        [110, -120],
        [50, -60],
        [to, 0],
      ])
      expect(next!.filter(p => p.id < 1000)).toHaveLength(3)
      const order = [170, 110, 50].map(x => corners!.findIndex(c => Math.abs(c[0] - x) < 4 && c[1] < -50))
      expect(order).toEqual([...order].sort((a, b) => a - b))
      expect(order[0]).toBeGreaterThan(0)
    }
  })
})

describe('between two fixed ends', () => {
  const fixed: [Px, Px] = [
    [0, 0],
    [400, 0],
  ]
  const line = lineOf([[200, 100]])

  it('can be replaced as a whole', () => {
    const { line: next, corners } = redraw(
      line,
      [
        [3, 4],
        [200, -100],
        [396, -4],
      ],
      { fixed },
    )
    expect(next!.every(p => p.freehand)).toBe(true)
    expect([corners![0], corners!.at(-1)]).toEqual(fixed)
    expect(corners).toHaveLength(next!.length + 2)
  })

  it('keeps a point when the stroke is straight', () => {
    const { line: next, corners } = redraw(
      line,
      [
        [400, 0],
        [0, 0],
      ],
      { fixed },
    )
    expect(next).toHaveLength(1)
    expect(corners).toEqual([
      [0, 0],
      [200, 0],
      [400, 0],
    ])
  })

  it('allows only short strokes when the line is most of a loop', () => {
    const beside: Px[] = [
      [20, -20],
      [200, 60],
      [380, -20],
    ]
    const line = lineOf([
      [0, -400],
      [400, -400],
    ])
    expect(
      redraw(
        line,
        [
          [0, -30],
          [200, 60],
          [400, -30],
        ],
        { fixed },
      ).problem,
    ).toBeUndefined()
    expect(redraw(line, [[0, -30], ...beside, [400, -30]], { fixed, isLoop: true }).problem).toBe('aroundLoop')
    expect(
      redraw(
        line,
        [
          [150, -400],
          [200, -450],
          [250, -400],
        ],
        { fixed, isLoop: true },
      ).problem,
    ).toBeUndefined()
  })

  it('reaches from one to the other when both are close together', () => {
    const near: [Px, Px] = [
      [0, 0],
      [40, 0],
    ]
    const { corners } = redraw(
      lineOf([[20, 1]]),
      [
        [0, 0],
        [20, -60],
        [40, 0],
      ],
      { fixed: near, touch: true },
    )
    expect([corners![0], corners!.at(-1)]).toEqual(near)
  })

  it('works on an extension, whose other end is open', () => {
    const extension = lineOf([
      [200, 0],
      [200, 200],
    ])
    const { line: next, corners } = redraw(
      extension,
      [
        [0, 0],
        [100, -50],
        [200, 100],
      ],
      { fixed: [[0, 0]] },
    )
    expect(next!.at(-1)).toBe(extension[1])
    expect(corners![0]).toEqual([0, 0])
  })
})

it('needs room for the whole stroke, also on a full line', () => {
  const full = lineOf(
    Array.from({ length: MAX_LINE_POINTS }, (_, i): Px => [i / 2, 0]),
    { freehand: true },
  )
  const { line } = redraw(full, bump)
  expect(line!.length).toBeLessThan(MAX_LINE_POINTS)
  // Only two points would go.
  const zigzag = Array.from({ length: 30 }, (_, i): Px => [500 + (i % 2) * 20, -i * 20])
  expect(redraw(full, [...zigzag, [512, -300], [512, 0]]).problem).toBe('noRoom')
})

it('finds the line across the 180th meridian and on other copies of the world', () => {
  const screen = screenOf(ZOOM, [180, 10])
  const line = lineOf(
    [
      [-200, 0],
      [200, 0],
    ],
    { screen },
  )
  const { corners } = redraw(
    line,
    [
      [-100, 0],
      [0, 60],
      [100, 0],
    ],
    { screen },
  )
  expect(corners).toEqual([
    [-200, 0],
    [-100, 0],
    [0, 60],
    [100, 0],
    [200, 0],
  ])
  const copy = screenOf(ZOOM, [372, 47])
  const shifted = redraw(straight, bump, { screen: copy })
  expect(shifted.line).toHaveLength(6)
  // The coordinates of the line are those of its own copy.
  expect(shifted.dropped![0][0]).toBeLessThan(-1000)
})
