// Asks the services behind the map templates whether the templates still work
// in a browser and whether the terms of use are still the ones that were read.
import { beforeAll, describe, it } from 'vitest'
import { MAP_LAYER_TEMPLATES, type MapLayerTemplate } from '@/lib/mapLayerTemplates'
import { layerArea, tileInMiddle } from '@/lib/mapLayerArea'
import { addressText, asksForImages, serviceAddress } from '@/lib/mapServiceAddress'
import type { TileCoordinate } from '@/lib/tileTemplate'
import { tileAt } from '@/lib/webMercator'
import { PRODUCT_LICENSE, SERVICE_TERMS } from './mapLayerTerms'
import { describedBy, HTTPS_PAGE, imageOf, load, loadAsBrowser } from './mapServices'

const HTTP_PAGE = 'http://skadia.example:8080'
const PRODUCT_CATALOG = 'https://geodaten.bayern.de/opengeodata/json/opengeodata_datensaetze.json'

/** Where maps show something that are empty in the middle of their area. */
const SHOWN_AT: Partial<Record<string, [lng: number, lat: number]>> = {
  bavariaRockfall: [10.3, 47.42],
  bavariaLandslides: [10.3, 47.42],
}

const unique = (values: (string | null)[]) => [...new Set(values.filter(value => value !== null))]

/** Address of the service that draws the map of a template, null for ready-made tiles. */
const mapService = ({ layer }: MapLayerTemplate): string | null =>
  asksForImages(layer.url_template) ? addressText(serviceAddress(layer.url_template)!) : null

/** Name of the product in the catalog of the surveying office, null for other providers. */
function product({ source }: MapLayerTemplate): string | null {
  const url = new URL(source)
  return url.hostname === new URL(PRODUCT_CATALOG).hostname ? url.searchParams.get('pn') : null
}

beforeAll(loadAsBrowser)

describe.each(MAP_LAYER_TEMPLATES)('$id', template => {
  const { layer } = template
  const service = mapService(template)
  const overview = tileInMiddle(layerArea(layer)!, layer.url_template, layer.min_zoom, layer.max_zoom)!
  const shownAt = SHOWN_AT[template.id]
  const tile = shownAt ? tileAt(shownAt, overview.z) : overview

  const image = (coordinate: TileCoordinate) => imageOf(layer, coordinate, template.httpsOnly ? HTTPS_PAGE : HTTP_PAGE)

  it('sends images to browsers', async ({ expect }) => {
    const shown = await image(tile)
    // Far outside of its area a service draws nothing, but still sends an image.
    if (service !== null) expect(shown.equals(await image({ ...tile, x: 0 }))).toBe(false)
  })

  it('sends images at the largest zoom level', async () => {
    const steps = 2 ** (layer.max_zoom! - tile.z)
    await image({ z: layer.max_zoom!, x: (tile.x + 0.5) * steps, y: (tile.y + 0.5) * steps })
  })

  it.runIf(service !== null)('is offered with all its layers', async ({ expect }) => {
    const offered = (await describedBy(service!)).layers.map(({ name }) => name)
    const requested = new URL(layer.url_template).searchParams.get('LAYERS')!.split(',')
    expect(offered).toEqual(expect.arrayContaining(requested))
  })
})

describe('terms of use', () => {
  it.for(unique(MAP_LAYER_TEMPLATES.map(mapService)))('of the service %s', async (address, { expect }) => {
    const { fees, accessConstraints } = await describedBy(address)
    expect({ fees, accessConstraints }).toEqual(SERVICE_TERMS[address])
  })

  it('of the products', async ({ expect }) => {
    const answer: { datensaetze: { produkt_produktname: string; produkt_lizenz: string }[] } = await (
      await load(PRODUCT_CATALOG)
    ).json()
    for (const name of unique(MAP_LAYER_TEMPLATES.map(product))) {
      // The catalog lists a product once for each way to get it.
      const entries = answer.datensaetze.filter(entry => entry.produkt_produktname === name)
      expect(unique(entries.map(entry => entry.produkt_lizenz)), name).toEqual([PRODUCT_LICENSE])
    }
  })
})
