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
import { shippedOverlay } from './shippedOverlays'

const MIGRATIONS = path.resolve(import.meta.dirname, '../../../services/api/internal/migrate/migrations')
const migration = readdirSync(MIGRATIONS).find(name => name.endsWith('_map_layers_weather.up.sql'))!
/** Key and name of the maps, as they are installed. */
const INSTALLED = [
  ...readFileSync(path.join(MIGRATIONS, migration), 'utf8').matchAll(/\(\d+, '(\w+)', '([^']+)',/g),
].map(([, key, name]) => ({ key, name, scope: 'instance', is_system: true }) as MapLayer)

it('knows every shipped weather map by the name it is installed with, in all languages', () => {
  expect(INSTALLED).toHaveLength(5)
  for (const layer of INSTALLED) expect(shippedOverlay(layer)?.name).toBe(layer.name)
  const keys = INSTALLED.map(({ key }) => key).sort()
  for (const { map } of [de, en, es, fr, it_]) {
    expect(Object.keys(map.shippedOverlays.names).sort()).toEqual(keys)
    expect(Object.keys(map.shippedOverlays.notes).sort()).toEqual(keys)
  }
})

it('translates the name unless the administrator renamed the map or made it', () => {
  const radar = INSTALLED.find(({ key }) => key === 'dwd_rain_radar')!
  const name = (extra: Partial<MapLayer> = {}) => displayMapLayerName({ ...radar, ...extra }, i18n.t)
  expect(name()).toBe('Regenradar')
  expect(name({ name: 'Radar for the club' })).toBe('Radar for the club')
  expect(name({ is_system: false })).toBe('Rain radar')
})
