// Asks the service behind the weather maps that every installation starts with
// whether the maps still work in a browser and may still be used freely.
import { createHash } from 'node:crypto'
import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { beforeAll, describe, it } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { addressText, serviceAddress } from '@/lib/mapServiceAddress'
import { loadOverlayService } from '@/lib/overlayService'
import { withTime } from '@/lib/tileTemplate'
import { tileAt } from '@/lib/webMercator'
import { SATELLITE_POLICY, WEATHER_DESCRIPTIONS, WEATHER_LICENSE, WEATHER_TERMS } from './mapLayerTerms'
import { describedBy, htmlOf, imageOf, load, loadAsBrowser, passageOf, wording } from './mapServices'

const MIGRATIONS = path.resolve(import.meta.dirname, '../../services/api/internal/migrate/migrations')
const migration = readdirSync(MIGRATIONS).find(name => name.endsWith('_map_layers_weather.up.sql'))!
/**
 * Key, address and largest zoom level of the maps, as they are installed. A later
 * migration that changes one of them has to be read here, too.
 */
const MAPS = [
  ...readFileSync(path.join(MIGRATIONS, migration), 'utf8').matchAll(
    /\(\d+, '(?<key>\w+)', '[^']*',\s+'(?<address>https:[^']+)',\s+'[^']*',\s+(?<maxZoom>\d+),/g,
  ),
].map(({ groups }) => ({
  key: groups!.key,
  url_template: groups!.address,
  max_zoom: Number(groups!.maxZoom),
}))

const HOUR_MS = 60 * 60 * 1000
/** How far from the present the nearest time may be. The other maps have hourly forecasts. */
const NEAREST_HOURS: Partial<Record<string, number>> = { dwd_rain_radar: 1, dwd_satellite: 9 }
/** A place that all maps cover. */
const SHOWN_AT: [lng: number, lat: number] = [10.5, 50]

beforeAll(loadAsBrowser)

it('reads the weather maps', ({ expect }) => {
  expect(MAPS.map(({ key }) => key).sort()).toEqual([
    'dwd_rain_forecast',
    'dwd_rain_radar',
    'dwd_satellite',
    'dwd_temperature_forecast',
    'dwd_wind_forecast',
  ])
})

describe.each(MAPS)('$key', ({ key, url_template, max_zoom }) => {
  const layer = { source_kind: 'raster_tiles', url_template, tile_size: 512 } as MapLayer & {
    url_template: string
    tile_size: number
  }
  const service = addressText(serviceAddress(url_template)!)
  const tile = tileAt(SHOWN_AT, 6)

  it('sends the current image to browsers, also at the largest zoom level', async ({ expect }) => {
    const image = await imageOf(layer, tile)
    // Without rain two tiles may be the same, otherwise that means they are empty.
    if (!key.includes('rain')) expect(image.equals(await imageOf(layer, { ...tile, x: tile.x + 1 }))).toBe(false)
    await imageOf(layer, tileAt(SHOWN_AT, max_zoom))
  })

  it('is offered with times around the present and sends an image for one of them', async ({ expect }) => {
    const { times } = await loadOverlayService(layer, new AbortController().signal)
    const near = times.find(({ at }) => Math.abs(at - Date.now()) < (NEAREST_HOURS[key] ?? 2) * HOUR_MS)
    expect(near, `one of ${times.length} times`).toBeDefined()
    await imageOf({ ...layer, url_template: withTime(url_template, near!.value) }, tile)
  })

  it('has the terms of use and the description that were read', async ({ expect }) => {
    const { fees, accessConstraints } = await describedBy(service)
    expect({ fees, accessConstraints }).toEqual(WEATHER_TERMS)
    const response = await load(`${service}?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetCapabilities`)
    const layers = new DOMParser().parseFromString(await response.text(), 'text/xml').querySelectorAll('Layer')
    const child = (element: Element, name: string) =>
      [...element.children].find(({ localName }) => localName === name)?.textContent ?? ''
    const requested = new URL(url_template).searchParams.get('LAYERS')
    const offered = [...layers].find(element => child(element, 'Name') === requested)
    expect(offered, requested!).toBeDefined()
    expect(wording(child(offered!, 'Abstract'))).toBe(wording(WEATHER_DESCRIPTIONS[key]))
  })
})

it.for(WEATHER_LICENSE)('the terms on $page are those that were read', async ({ page, text }, { expect }) => {
  expect(await passageOf(page, text)).toBe(wording(text))
})

it('the data policy for the satellite images is the one that was read', async ({ expect }) => {
  const { page, document, sha256 } = SATELLITE_POLICY
  const links = [...(await htmlOf(page)).querySelectorAll('a')].map(link => link.getAttribute('href'))
  expect(links, `the links on ${page}`).toContain(document)
  const file = (await htmlOf(document)).querySelector('[data-file-url]')?.getAttribute('data-file-url')
  expect(file, `the file on ${document}`).toBeTruthy()
  const answer = await load(file!)
  const content = await answer.bytes()
  expect(createHash('sha256').update(content).digest('hex'), `${file}, HTTP ${answer.status}`).toBe(sha256)
})
