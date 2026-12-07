import { createPropertyExpression, latest, type StylePropertySpecification } from '@maplibre/maplibre-gl-style-spec'
import { describe, expect, it, vi } from 'vitest'
import {
  normaliseSummitProperties,
  PASS_IMAGE_UNVISITED,
  PASS_IMAGE_VISITED,
  rasteriseSummitMarkerImage,
  registerSummitMarkerImages,
  SUMMIT_IMAGE_UNVISITED,
  SUMMIT_IMAGE_VISITED,
  SUMMIT_MARKER_FILL,
  SUMMIT_MARKER_IMAGE_IDS,
  SUMMIT_MARKER_PIXEL_RATIO,
  SUMMIT_MARKER_UNVISITED_FILL,
  SUMMIT_MARKER_UNVISITED_OPACITY,
  summitMarkerParts,
  summitMarkerSvg,
  SUMMIT_ICON_IMAGE_EXPRESSION,
  TRACK_SUMMIT_ICON_IMAGE_EXPRESSION,
  type SummitMarkerRasteriser,
} from './summitMarkers'

function fakeRasteriser() {
  const calls: Array<{ fills: Array<string | undefined>; pixels: number; opacity: number }> = []
  const rasterise: SummitMarkerRasteriser = (parts, { pixels, opacity }) => {
    calls.push({ fills: parts.map(p => p.fill), pixels, opacity })
    return { width: pixels, height: pixels, data: new Uint8ClampedArray(pixels * pixels * 4) }
  }
  return { rasterise, calls }
}

function fakeMap() {
  const images = new Map<string, unknown>()
  const handlers = new Map<string, (id: string) => void>()
  return {
    images,
    handlers,
    setMissingStyleImageResolver: vi.fn((cb: ((id: string) => void) | null) => {
      if (cb) handlers.set('resolver', cb)
      else handlers.delete('resolver')
    }),
    hasImage: vi.fn((id: string) => images.has(id)),
    addImage: vi.fn((id: string, image: unknown) => {
      images.set(id, image)
    }),
    missing(id: string) {
      handlers.get('resolver')?.(id)
    },
  }
}

describe('summit marker shapes', () => {
  it('draws summits as a triangle with snow cap and passes as a diamond with a dip', () => {
    const summit = summitMarkerParts('summit', '#123456')
    const pass = summitMarkerParts('pass', '#123456')
    expect(summit).toHaveLength(2)
    expect(summit[0].fill).toBe('#123456')
    expect(summit[0].stroke).toBe('#ffffff')
    expect(pass).toHaveLength(2)
    expect(pass[0].d).not.toBe(summit[0].d)
    // The dip is an open stroke, not a filled area.
    expect(pass[1].fill).toBeUndefined()
    expect(pass[1].stroke).toBe('#ffffff')
  })

  it('renders standalone SVG markup with the shared paths', () => {
    const svg = summitMarkerSvg('summit', { fill: '#f97316', size: 28 })
    expect(svg).toContain('width="28"')
    expect(svg).toContain('fill="#f97316"')
    for (const part of summitMarkerParts('summit', '#f97316')) expect(svg).toContain(`d="${part.d}"`)
    expect(svg).not.toContain('opacity=')
    expect(summitMarkerSvg('pass', { fill: '#000', size: 24, opacity: 0.5 })).toContain('opacity="0.5"')
  })
})

describe('summit marker images', () => {
  it('rasterises the four images with variant E colours', () => {
    const { rasterise, calls } = fakeRasteriser()
    for (const id of SUMMIT_MARKER_IMAGE_IDS) expect(rasteriseSummitMarkerImage(id, rasterise)).not.toBeNull()
    expect(SUMMIT_MARKER_IMAGE_IDS).toEqual(
      expect.arrayContaining([SUMMIT_IMAGE_UNVISITED, SUMMIT_IMAGE_VISITED, PASS_IMAGE_UNVISITED, PASS_IMAGE_VISITED]),
    )
    const byId = Object.fromEntries(SUMMIT_MARKER_IMAGE_IDS.map((id, i) => [id, calls[i]]))
    expect(byId[SUMMIT_IMAGE_UNVISITED].fills[0]).toBe(SUMMIT_MARKER_UNVISITED_FILL)
    expect(byId[SUMMIT_IMAGE_UNVISITED].opacity).toBe(SUMMIT_MARKER_UNVISITED_OPACITY)
    expect(byId[SUMMIT_IMAGE_VISITED].fills[0]).toBe(SUMMIT_MARKER_FILL)
    expect(byId[SUMMIT_IMAGE_VISITED].opacity).toBe(1)
    expect(byId[PASS_IMAGE_UNVISITED].fills[0]).toBe(SUMMIT_MARKER_UNVISITED_FILL)
    expect(byId[PASS_IMAGE_VISITED].fills[0]).toBe(SUMMIT_MARKER_FILL)
    expect(calls.every(c => c.pixels === 24 * SUMMIT_MARKER_PIXEL_RATIO)).toBe(true)
    expect(rasteriseSummitMarkerImage('unknown-image', rasterise)).toBeNull()
  })

  it('adds images through the missing-image resolver, once, and ignores foreign ids', () => {
    const { rasterise, calls } = fakeRasteriser()
    const map = fakeMap()
    registerSummitMarkerImages(map as never, rasterise)

    map.missing(SUMMIT_IMAGE_VISITED)
    map.missing(SUMMIT_IMAGE_VISITED)
    map.missing('some-other-icon')

    expect(map.addImage).toHaveBeenCalledTimes(1)
    expect(map.addImage).toHaveBeenCalledWith(SUMMIT_IMAGE_VISITED, expect.anything(), {
      pixelRatio: SUMMIT_MARKER_PIXEL_RATIO,
    })
    expect(calls).toHaveLength(1)
  })

  it('recreates images after a style reload cleared them', () => {
    const { rasterise } = fakeRasteriser()
    const map = fakeMap()
    registerSummitMarkerImages(map as never, rasterise)
    map.missing(PASS_IMAGE_UNVISITED)
    map.images.clear() // setStyle drops all images
    map.missing(PASS_IMAGE_UNVISITED)
    expect(map.addImage).toHaveBeenCalledTimes(2)
  })

  it('skips the image when no drawing surface is available and unsubscribes on cleanup', () => {
    const map = fakeMap()
    const unregister = registerSummitMarkerImages(map as never, () => null)
    map.missing(SUMMIT_IMAGE_UNVISITED)
    expect(map.addImage).not.toHaveBeenCalled()
    unregister()
    expect(map.setMissingStyleImageResolver).toHaveBeenLastCalledWith(null)
    expect(map.handlers.has('resolver')).toBe(false)
  })
})

describe('normaliseSummitProperties', () => {
  it('reads the elevation from ele, eleM or ele_m', () => {
    expect(normaliseSummitProperties({ ele: 1200 }).ele).toBe(1200)
    expect(normaliseSummitProperties({ eleM: 1300 }).ele).toBe(1300)
    expect(normaliseSummitProperties({ ele_m: 1400 }).ele).toBe(1400)
    expect(normaliseSummitProperties({ ele_m: 1400, ele: 1399 }).ele).toBe(1400)
    expect(normaliseSummitProperties({ ele_m: null, ele: 1399 }).ele).toBe(1399)
    expect(normaliseSummitProperties({ ele: '987.5' }).ele).toBe(987.5)
  })

  it('maps missing or invalid elevations to null', () => {
    expect(normaliseSummitProperties({}).ele).toBeNull()
    expect(normaliseSummitProperties({ ele: Number.NaN }).ele).toBeNull()
    expect(normaliseSummitProperties({ ele: '' }).ele).toBeNull()
    expect(normaliseSummitProperties({ ele: 'high' }).ele).toBeNull()
  })

  it('derives the kind from kind or category', () => {
    expect(normaliseSummitProperties({ kind: 'pass' }).kind).toBe('pass')
    expect(normaliseSummitProperties({ category: 'pass' }).kind).toBe('pass')
    expect(normaliseSummitProperties({ category: 'summit' }).kind).toBe('summit')
    expect(normaliseSummitProperties({ kind: 'water', category: 'pass' }).kind).toBe('pass')
    expect(normaliseSummitProperties({}).kind).toBe('summit')
  })

  it('treats only a literal true as visited and defaults the name', () => {
    expect(normaliseSummitProperties({ visited: true }).visited).toBe(true)
    expect(normaliseSummitProperties({ visited: 'true' }).visited).toBe(false)
    expect(normaliseSummitProperties({}).visited).toBe(false)
    expect(normaliseSummitProperties({}).name).toBe('')
    expect(normaliseSummitProperties({ name: 'Synthetic Peak' }).name).toBe('Synthetic Peak')
  })
})

describe('icon-image expressions', () => {
  function iconFor(expr: unknown, properties: Record<string, unknown>): string {
    const spec = (latest as unknown as { layout_symbol: Record<string, StylePropertySpecification> }).layout_symbol[
      'icon-image'
    ]
    const parsed = createPropertyExpression(expr, 'icon-image', spec)
    if (parsed.result !== 'success') throw new Error(JSON.stringify(parsed.value))
    const evaluator = parsed.value as unknown as {
      evaluate: (globals: { zoom: number }, feature: { type: 'Point'; properties: Record<string, unknown> }) => unknown
    }
    return String(evaluator.evaluate({ zoom: 12 }, { type: 'Point', properties }))
  }

  it('picks the image by kind and visited state on the overlay', () => {
    expect(iconFor(SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'summit', visited: true })).toBe(SUMMIT_IMAGE_VISITED)
    expect(iconFor(SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'summit', visited: false })).toBe(SUMMIT_IMAGE_UNVISITED)
    expect(iconFor(SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'pass', visited: true })).toBe(PASS_IMAGE_VISITED)
    expect(iconFor(SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'pass', visited: false })).toBe(PASS_IMAGE_UNVISITED)
  })

  it('always uses the full slate look for summits on a track', () => {
    expect(iconFor(TRACK_SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'summit', visited: false })).toBe(SUMMIT_IMAGE_VISITED)
    expect(iconFor(TRACK_SUMMIT_ICON_IMAGE_EXPRESSION, { kind: 'pass', visited: false })).toBe(PASS_IMAGE_VISITED)
  })
})
