import {
  createExpression,
  featureFilter,
  latest,
  validateStyleMin,
  type FilterSpecification,
  type StyleSpecification,
} from '@maplibre/maplibre-gl-style-spec'
import { describe, expect, it } from 'vitest'
import type { NoticeSourceStatus } from '@/api/geoNotices'
import {
  CLOSURE_LINE_LAYERS,
  CLOSURE_SYMBOL_LAYERS,
  closureAttribution,
  closureLayers,
  closurePhase,
  closureSource,
  TRAIL_CLOSURES,
} from './trailClosures'

const at = (text: string) => Date.parse(text) / 1000
const NOW = at('2030-01-10T12:00:00Z')

interface Properties {
  id: number
  kind: string
  climbing_only: boolean
  from: number
  until?: number
  first_day: string
}
const notice = (from: string, until?: string, more: Partial<Properties> = {}): Properties => ({
  id: 1,
  kind: 'closure',
  climbing_only: false,
  from: at(from),
  first_day: from.slice(0, 10),
  ...(until && { until: at(until) }),
  ...more,
})

const layer = (id: string, climbing = false) =>
  closureLayers({ now: NOW, climbing, startLabel: date => `from ${date}` }).find(each => each.id === id)!

function draws(id: string, properties: Properties, { climbing = false, type = 2 } = {}): boolean {
  const filter = featureFilter(layer(id, climbing).filter as FilterSpecification, 'layers[0].filter')
  return filter.filter({ zoom: 14 }, { type, properties } as never)
}

const [SOON, LINES] = CLOSURE_LINE_LAYERS
const SYMBOLS = CLOSURE_SYMBOL_LAYERS[1]

describe('closed trails on the map', () => {
  it.each([
    ['applies now', notice('2030-01-01T00:00:00Z', '2030-02-01T00:00:00Z'), LINES],
    ['starts this moment', notice('2030-01-10T12:00:00Z', '2030-02-01T00:00:00Z'), LINES],
    ['has no known end', notice('2020-01-01T00:00:00Z'), LINES],
    ['starts today', notice('2030-01-10T18:00:00Z', '2030-02-01T00:00:00Z'), SOON],
    ['starts in 14 days', notice('2030-01-24T00:00:00Z', '2030-02-01T00:00:00Z'), SOON],
    ['starts in 15 days', notice('2030-01-25T00:00:00Z', '2030-02-01T00:00:00Z'), null],
    ['has ended this moment', notice('2030-01-01T00:00:00Z', '2030-01-10T12:00:00Z'), null],
  ])('a notice that %s', (_, properties, drawnBy) => {
    expect(CLOSURE_LINE_LAYERS.filter(id => draws(id, properties))).toEqual(drawnBy ? [drawnBy] : [])
    expect(draws(SYMBOLS, properties, { type: 1 })).toBe(drawnBy !== null)
  })

  it('shows closed climbing rocks only on request', () => {
    const rock = notice('2030-01-01T00:00:00Z', undefined, { climbing_only: true })
    expect(draws(SYMBOLS, rock, { type: 1 })).toBe(false)
    expect(draws(SYMBOLS, rock, { type: 1, climbing: true })).toBe(true)
  })

  it('names the day only on notices that start soon, and gives closures the first place', () => {
    const { layout } = layer(SYMBOLS)
    const value = (name: 'text-field' | 'icon-image' | 'symbol-sort-key', properties: Properties) => {
      const parsed = createExpression(
        (layout as Record<string, unknown>)[name],
        `layers[0].layout.${name}`,
        latest.layout_symbol[name] as never,
      )
      if (parsed.result === 'error') throw new Error(JSON.stringify(parsed.value))
      const found = parsed.value.evaluate({ zoom: 14 }, { type: 1, properties } as never)
      return typeof found === 'number' ? found : String(found)
    }
    const current = notice('2030-01-01T00:00:00Z')
    const later = notice('2030-01-13T00:00:00Z')
    // The day before in UTC: the place is east of Greenwich.
    const eastern = notice('2030-01-12T23:00:00Z', undefined, { first_day: '2030-01-13' })
    expect(value('text-field', current)).toBe('')
    expect(value('text-field', later)).toMatch(/^from .*13/)
    expect(value('text-field', eastern)).toBe(value('text-field', later))
    expect(value('icon-image', current)).toBe('notice-closure')
    expect(value('icon-image', later)).toBe('notice-closure-soon')
    const ranks = [current, later, { ...current, kind: 'hint' }, { ...later, kind: 'hint' }].map(p =>
      value('symbol-sort-key', p),
    )
    expect(ranks).toEqual([0, 1, 2, 3])
  })

  it('gives the map a source and layers that it accepts', () => {
    const style = {
      version: 8,
      glyphs: 'https://example.test/{fontstack}/{range}.pbf',
      sources: { [TRAIL_CLOSURES]: closureSource('a', 'b') },
      layers: closureLayers({ now: NOW, climbing: false, startLabel: String }),
    }
    expect(validateStyleMin(style as StyleSpecification)).toEqual([])
  })
})

describe('a single notice', () => {
  it.each([
    ['2030-01-01T00:00:00Z', '2030-02-01T00:00:00Z', false, 'applies'],
    ['2030-01-10T12:00:00Z', '2030-02-01T00:00:00Z', false, 'applies'],
    ['2030-01-01T00:00:00Z', '2030-01-10T12:00:01Z', false, 'applies'],
    ['2030-01-01T00:00:00Z', '2030-01-10T12:00:00Z', false, null],
    ['2030-01-01T00:00:00Z', '2030-01-05T00:00:00Z', true, 'applies'],
    ['2030-01-10T12:00:01Z', '2030-02-01T00:00:00Z', false, 'soon'],
    ['2030-01-24T12:00:00Z', '2030-02-01T00:00:00Z', false, 'soon'],
    ['2030-01-24T12:00:01Z', '2030-02-01T00:00:00Z', false, null],
  ])('from %s until %s (provisional: %s) counts as on the layer', (from, until, end_provisional, phase) => {
    expect(closurePhase({ from, until, end_provisional }, NOW)).toBe(phase)
    // The tiles leave out a provisional end.
    const properties = notice(from, end_provisional ? undefined : until)
    expect(draws(LINES, properties)).toBe(phase === 'applies')
    expect(draws(SOON, properties)).toBe(phase === 'soon')
  })
})

describe('the source of the tiles', () => {
  it('names authors whose license asks for it, as text', () => {
    const credit = (name: string, required: boolean) => ({
      author: { name },
      license: { name: 'L', uri: 'https://example.test' },
      required,
      datasets: [],
    })
    const source = {
      name: 'Source',
      credits: [credit('<b>Park</b>', true), credit('Free', false), credit('Source', true)],
    } as unknown as NoticeSourceStatus
    expect(closureAttribution([source])).toBe('Source, &lt;b&gt;Park&lt;/b&gt;')
  })

  it('asks for the tiles of one state', () => {
    expect(closureSource('a b', '').tiles).toEqual([
      `${window.location.origin}/api/v1/geo-notices/tiles/{z}/{x}/{y}?state=a%20b`,
    ])
  })
})
