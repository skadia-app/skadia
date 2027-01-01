import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import i18n from 'i18next'
import { expect, it } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import de from '@/i18n/locales/de.json'
import en from '@/i18n/locales/en.json'
import es from '@/i18n/locales/es.json'
import fr from '@/i18n/locales/fr.json'
import it_ from '@/i18n/locales/it.json'
import { displayMapLayerName } from './i18nDisplay'
import { rasterOverlay } from './mapOverlay'
import { hasOverlayTimes, renderFingerprint } from './mapLayerSource'
import { MISSING } from './radar/composite'
import { colour, NO_DATA } from './radar/tile'
import { localiseRadarCredit, shippedOverlay } from './shippedOverlays'

const MIGRATIONS = path.resolve(import.meta.dirname, '../../../services/api/internal/migrate/migrations')
const migration = readdirSync(MIGRATIONS).find(name => name.endsWith('_map_layers_weather.up.sql'))!
/** Key and name of the maps, as they are installed. */
const INSTALLED = [
  ...readFileSync(path.join(MIGRATIONS, migration), 'utf8').matchAll(/\(\d+, '(\w+)', '([^']+)',/g),
].map(([, key, name]) => ({ key, name, scope: 'instance', is_system: true }) as MapLayer)

it('knows every shipped weather map by the name it is installed with, in all languages', () => {
  const radar = readdirSync(MIGRATIONS).find(name => name.endsWith('_map_layers_radar.up.sql'))!
  const [, key, name] = /SELECT '(\w+)', 'overlay', '([^']+)', 'radar_composite'/.exec(
    readFileSync(path.join(MIGRATIONS, radar), 'utf8'),
  )!
  const installed = [...INSTALLED, { key, name, is_system: true } as MapLayer]
  expect(installed).toHaveLength(6)
  for (const layer of installed) expect(shippedOverlay(layer)?.name).toBe(layer.name)
  const keys = installed.map(({ key }) => key).sort()
  for (const { map } of [de, en, es, fr, it_]) {
    expect(Object.keys(map.shippedOverlays.names).sort()).toEqual(keys)
    expect(Object.keys(map.shippedOverlays.notes).sort()).toEqual(keys)
  }
})

it('translates the name unless the administrator renamed the map or made it', () => {
  const radar = INSTALLED.find(({ key }) => key === 'dwd_rain_radar')!
  const name = (extra: Partial<MapLayer> = {}) => displayMapLayerName({ ...radar, ...extra }, i18n.t)
  expect(name()).toBe('Regenradar Deutschland')
  expect(name({ name: 'Radar for the club' })).toBe('Radar for the club')
  expect(name({ is_system: false })).toBe('Rain radar')
})

it('keeps an observation independent of a custom name and zoom limits', () => {
  const radar = {
    scope: 'instance',
    is_system: true,
    source_kind: 'radar_composite',
    key: 'eumetnet_radar',
    name: 'European rain radar',
    time_mode: 'none',
  } as MapLayer
  const renamed = { ...radar, name: 'Clouds', min_zoom: 12, max_zoom: 13 }
  expect(displayMapLayerName(radar, i18n.t)).toBe('Regenradar Europa')
  expect(displayMapLayerName(renamed, i18n.t)).toBe('Clouds')
  expect(hasOverlayTimes(renamed)).toBe(true)
  expect(renderFingerprint(renamed)).toBe(renderFingerprint(radar))
  expect(rasterOverlay(renamed, null)).toBeNull()
  const overlay = rasterOverlay(renamed, 'image')!
  expect(Object.values(overlay.sources)[0]).toMatchObject({
    tiles: ['radar://{z}/{x}/{y}/image'],
    maxzoom: 7,
    tileSize: 256,
  })
  expect(overlay.layers[0].paint).toMatchObject({ 'raster-resampling': 'nearest' })
})

it('marks exactly the grey pixels for the coverage check, also across mask bytes', () => {
  const mask = new Uint8Array(2)
  const pixels = colour(new Float32Array([NaN, MISSING, 6, 7, 10, 20, 45, MISSING, MISSING, NaN]), mask)
  expect([...mask]).toEqual([130, 1])
  expect([...pixels.slice(0, 4)]).toEqual([0, 0, 0, 0])
  expect([...pixels.slice(4, 8)]).toEqual(NO_DATA)
})

it('retains the translated processing note with any radar credit', () => {
  const radar = readdirSync(MIGRATIONS).find(name => name.endsWith('_map_layers_radar.up.sql'))!
  const [, attribution] = /'(EUMETNET OPERA,[^']+)'/.exec(readFileSync(path.join(MIGRATIONS, radar), 'utf8'))!
  const layer = { source_kind: 'radar_composite', attribution } as MapLayer
  const t = i18n.getFixedT('en')
  expect(attribution).toMatch(/CC BY 4.0<\/a>$/)
  expect(localiseRadarCredit(layer, t).attribution).toBe(attribution + ', colourised')
  expect(localiseRadarCredit({ ...layer, attribution: 'OPERA' }, t).attribution).toBe('OPERA, colourised')
  expect(localiseRadarCredit({ ...layer, attribution: undefined }, t).attribution).toBe('colourised')
  expect(localiseRadarCredit(INSTALLED[0], t)).toBe(INSTALLED[0])
})
