import {
  createExpression,
  featureFilter,
  latest,
  validateStyleMin,
  type FilterSpecification,
  type StyleSpecification,
} from '@maplibre/maplibre-gl-style-spec'
import { describe, expect, it, vi } from 'vitest'
import type { AvalancheService } from '@/api/geoNotices'
import {
  addAvalancheImages,
  AVALANCHE_AREAS,
  AVALANCHE_REPORTS,
  avalancheAttribution,
  avalancheLayers,
  DANGER_LEVELS,
} from './avalancheReports'
import { noticeSource } from './noticeTiles'

const at = (text: string) => Date.parse(text) / 1000
const NOW = at('2030-01-10T12:00:00Z')

interface Properties {
  until: number
  gap: boolean
  level?: number
}
const region = (until: string, more: Partial<Properties> = {}): Properties => ({
  until: at(until),
  gap: false,
  level: 3,
  ...more,
})

const layers = avalancheLayers({ now: NOW })
const short = (id: string) => id.replace(`${AVALANCHE_REPORTS}:`, '')
const drawnBy = (properties: Properties) =>
  layers
    .filter(({ filter }) =>
      featureFilter(filter as FilterSpecification, 'filter').filter({ zoom: 8 }, { type: 3, properties } as never),
    )
    .map(({ id }) => short(id))

function value(id: string, kind: 'paint' | 'layout', name: string, properties: Properties): unknown {
  const layer = layers.find(each => short(each.id) === id)!
  const spec = (latest as unknown as Record<string, Record<string, unknown>>)[`${kind}_${layer.type}`][name]
  const parsed = createExpression((layer[kind] as Record<string, unknown>)[name], `${id}.${name}`, spec as never)
  if (parsed.result === 'error') throw new Error(JSON.stringify(parsed.value))
  return parsed.value.evaluate({ zoom: 8 }, { type: 3, properties } as never)
}

describe('avalanche reports on the map', () => {
  it.each([
    ['applies', region('2030-01-10T16:00:00Z'), ['areas', 'borders', 'numbers'], '3', 0.6],
    [
      'has the highest level',
      region('2030-01-10T16:00:00Z', { level: 5 }),
      ['areas', 'highest', 'borders', 'numbers'],
      '5',
      0,
    ],
    ['has just ended', region('2030-01-10T12:00:00Z'), ['areas', 'gaps', 'numbers'], '?', 0.2],
    [
      'with the highest level has just ended',
      region('2030-01-10T12:00:00Z', { level: 5 }),
      ['areas', 'gaps', 'numbers'],
      '?',
      0.2,
    ],
    [
      'has an unreadable level',
      region('2030-01-10T16:00:00Z', { level: undefined, gap: true }),
      ['areas', 'gaps', 'numbers'],
      '?',
      0.2,
    ],
  ])('a report that %s', (_, properties, ids, number, opacity) => {
    expect(drawnBy(properties)).toEqual(ids)
    expect(value('numbers', 'layout', 'text-field', properties)).toHaveProperty('sections.0.text', number)
    expect(value('areas', 'paint', 'fill-opacity', properties)).toBe(opacity)
  })

  it('has only a border and a place to click where the service gives no level', () => {
    const properties = region('2030-01-10T16:00:00Z', { level: undefined })
    expect(drawnBy(properties)).toEqual(['areas', 'borders'])
    expect(value('areas', 'paint', 'fill-opacity', properties)).toBe(0)
  })

  it('disappears 48 hours after its end', () => {
    expect(drawnBy(region('2030-01-08T12:00:01Z'))).not.toEqual([])
    expect(drawnBy(region('2030-01-08T12:00:00Z'))).toEqual([])
  })

  it('has a colour of its own for each level, and grey for a missing one', () => {
    const color = (more: Partial<Properties>) =>
      String(value('areas', 'paint', 'fill-color', region('2030-01-10T16:00:00Z', more)))
    const colors = [...DANGER_LEVELS.map(level => color({ level })), color({ gap: true })]
    expect(new Set(colors).size).toBe(6)
  })

  it('gives higher numbers the first place', () => {
    const rank = (more: Partial<Properties>) =>
      value('numbers', 'layout', 'symbol-sort-key', region('2030-01-10T16:00:00Z', more)) as number
    const ranks = [rank({ level: 5 }), rank({ level: 4 }), rank({ level: 1 }), rank({ gap: true, level: undefined })]
    expect(ranks).toEqual([...ranks].sort((a, b) => a - b))
  })

  it('gives the map a source, an image and layers that it accepts', () => {
    const style = {
      version: 8,
      glyphs: 'https://example.test/{fontstack}/{range}.pbf',
      sources: { [AVALANCHE_REPORTS]: noticeSource('/a', 'b', 'c') },
      layers,
    }
    expect(validateStyleMin(style as StyleSpecification)).toEqual([])
    expect(layers.map(({ id }) => id)).toContain(AVALANCHE_AREAS)
    const map = { hasImage: () => false, addImage: vi.fn() }
    addAvalancheImages(map)
    expect(map.addImage).toHaveBeenCalledOnce()
    const [, { width, height, data }] = map.addImage.mock.calls[0]
    expect(data).toHaveLength(width * height * 4)
  })
})

it('links the services with a stored report in the credit on the map', () => {
  const service = (name: string, until: string | null): AvalancheService => ({
    id: name,
    source: 's',
    name,
    url: 'https://example.test/?a&b',
    until,
    last_success: until,
    stale: false,
    unknown_regions: 0,
  })
  const services = [service('<b>North</b>', '2030-01-10T16:00:00Z'), service('South', null)]
  expect(avalancheAttribution({ services })).toBe(
    '<a href="https://example.test/?a&amp;b">&lt;b&gt;North&lt;/b&gt;</a>',
  )
})
