import { describe, expect, it } from 'vitest'
import {
  addressMissing,
  changedValues,
  emptyLayerForm,
  formArea,
  layerFormProblems,
  layerFormValues,
  layerListError,
  layerToForm,
  layerSaveErrorText,
  newLayerFormValues,
  secretProblem,
  usesSecret,
  zoomLimitsInvalid,
} from './mapLayerForm'
import { createInstance, type TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import deLocale from '@/i18n/locales/de.json'
import enLocale from '@/i18n/locales/en.json'
import frLocale from '@/i18n/locales/fr.json'
import itLocale from '@/i18n/locales/it.json'
import esLocale from '@/i18n/locales/es.json'
import type { UserMapLayer } from '@/api/mapLayers'

const layer: UserMapLayer = {
  id: 1,
  name: 'Contours',
  role: 'overlay',
  source_kind: 'raster_tiles',
  url_template: ' https://tiles.example.org/{z}/{x}/{y}.png',
  min_zoom: 0,
  default_opacity: 0,
  enabled: true,
  sort_order: 0,
  proxy_through_backend: false,
  created_at: '2025-01-01T00:00:00Z',
  updated_at: '2025-01-01T00:00:00Z',
}
const changes = (update: Partial<ReturnType<typeof layerToForm<UserMapLayer>>>) =>
  changedValues(layerFormValues({ ...layerToForm(layer), ...update }), layerFormValues(layerToForm(layer)))

describe('mapLayerForm', () => {
  it('keeps 0 and shows a missing limit as empty', () => {
    expect(layerToForm(layer)).toMatchObject({ min_zoom: '0', max_zoom: '', default_opacity_pct: '0' })
  })

  it('sends only what changed', () => {
    expect(changes({})).toEqual({})
    expect(changes({ name: 'Summits', url_template: 'https://tiles.example.org/{z}/{x}/{y}.png' })).toEqual({
      name: 'Summits',
    })
    expect(changes({ min_zoom: '', max_zoom: '14' })).toEqual({ min_zoom: null, max_zoom: 14 })
  })

  it('says whether the address has a time', () => {
    const timed = 'https://maps.example.org/wms?TIME={time}&BBOX={bbox-epsg-3857}'
    expect(changes({ url_template: timed })).toEqual({ url_template: timed, time_mode: 'wms' })
    // Somebody else may have changed it meanwhile.
    expect(changes({ url_template: 'https://b.example.org/{z}/{x}/{y}.png' })).toMatchObject({ time_mode: 'none' })
    expect(layerFormValues(layerToForm({ ...layer, url_template: timed, source_kind: 'vector_style' }))).toMatchObject({
      time_mode: 'none',
    })
  })

  it('leaves the choice of who loads the tiles to raster tiles', () => {
    expect(changes({ proxy_through_backend: true })).toEqual({ proxy_through_backend: true })
    expect(changes({ proxy_through_backend: true, source_kind: 'vector_style' })).not.toHaveProperty(
      'proxy_through_backend',
    )
  })

  describe('with a key for the map server', () => {
    const withKey = { ...layer, proxy_through_backend: true, auth_header: 'X-Api-Key', has_secret: true }
    const form = layerToForm(withKey)
    const keyChanges = (update: Partial<typeof form>) =>
      changedValues(
        layerFormValues({ ...form, ...update }, withKey.url_template),
        layerFormValues(form, withKey.url_template),
      )
    const inAddress = 'https://tiles.example.org/{z}/{x}/{y}.png?key={secret}'

    it('never shows the stored key and keeps it when the field stays empty', () => {
      expect(form).toMatchObject({ auth_header: 'X-Api-Key', auth_secret: '' })
      expect(keyChanges({ name: 'Summits' })).toEqual({ name: 'Summits' })
      expect(keyChanges({ auth_header: 'Authorization ' })).toEqual({ auth_header: 'Authorization' })
    })

    it('sends a new key with the address it is meant for', () => {
      expect(keyChanges({ auth_secret: 'Bearer 1 ' })).toEqual({
        auth_secret: 'Bearer 1 ',
        url_template: 'https://tiles.example.org/{z}/{x}/{y}.png',
        time_mode: 'none',
      })
    })

    it('turns the map off when the key is deleted', () => {
      expect(keyChanges({ auth_secret: null })).toEqual({ auth_secret: null, enabled: false })
    })

    it('sends no key that nothing uses', () => {
      expect(keyChanges({ auth_header: '', auth_secret: 'k' })).toEqual({ auth_header: null })
      expect(keyChanges({ auth_header: '', auth_secret: null })).toEqual({ auth_header: null })
      expect(keyChanges({ proxy_through_backend: false, auth_secret: 'k' })).toEqual({
        proxy_through_backend: false,
        auth_header: null,
      })
    })

    it('knows when a key is missing or has two places', () => {
      const plain = { ...form, auth_header: '' }
      expect(usesSecret(plain)).toBe(false)
      expect(usesSecret({ ...plain, url_template: inAddress })).toBe(true)
      expect(usesSecret({ ...plain, url_template: inAddress.replace('?', '#') })).toBe(false)
      expect(usesSecret({ ...form, source_kind: 'vector_style' })).toBe(false)
      // A stored address stays as it is, a new one is translated.
      const escaped = inAddress.replace('{secret}', '%7Bsecret%7D')
      expect(usesSecret({ ...plain, url_template: escaped })).toBe(true)
      expect(usesSecret({ ...plain, url_template: escaped }, escaped)).toBe(false)
      expect(
        secretProblem({ ...plain, url_template: escaped }, { url_template: escaped, has_secret: false }, true),
      ).toBeNull()
      expect(secretProblem(plain, null, true)).toBeNull()
      expect(secretProblem(form, null, true)).toBe('secret_missing')
      expect(secretProblem(form, null, false)).toBeNull()
      expect(secretProblem(form, withKey, true)).toBeNull()
      expect(secretProblem({ ...form, auth_secret: 'k' }, null, true)).toBeNull()
      expect(secretProblem({ ...form, auth_secret: `Bearer ${'k'.repeat(1017)}` }, null, true)).toBeNull()
      for (const auth_secret of [' k', 'k ', ' ', 'schlüssel', 'k'.repeat(1025)]) {
        expect(secretProblem({ ...form, auth_secret }, withKey, false)).toBe('invalid_secret')
      }
      expect(secretProblem({ ...form, auth_secret: null }, withKey, true)).toBeNull()
      expect(secretProblem({ ...form, url_template: inAddress }, withKey, true)).toBe('auth_ambiguous')
    })
  })

  it('sends the sides of the area together and clears them together', () => {
    const area = { bounds_west: 10, bounds_south: 47, bounds_east: 12, bounds_north: 48 }
    const entered = { bounds_west: '10', bounds_south: '47', bounds_east: '12', bounds_north: '48' }
    expect(changes({ ...entered, tile_size: 512 })).toEqual({ ...area, tile_size: 512 })

    const stored = { ...layer, ...area }
    const edited = (update: Partial<ReturnType<typeof layerToForm<UserMapLayer>>>) =>
      changedValues(layerFormValues({ ...layerToForm(stored), ...update }), layerFormValues(layerToForm(stored)))
    expect(edited({ name: 'Summits' })).toEqual({ name: 'Summits' })
    expect(edited({ bounds_west: '9.5' })).toEqual({ ...area, bounds_west: 9.5 })
    expect(edited({ bounds_west: '', bounds_south: '', bounds_east: '', bounds_north: '' })).toEqual({
      bounds_west: null,
      bounds_south: null,
      bounds_east: null,
      bounds_north: null,
    })
  })

  it('has no area for a vector style', () => {
    const form = { ...emptyLayerForm('base'), source_kind: 'vector_style' as const, bounds_west: '10', tile_size: 512 }
    expect(formArea(form)).toEqual({ area: null, problem: null })
    expect(layerFormValues(form)).toMatchObject({ bounds_west: null, tile_size: 256 })
  })

  it('sends the address that belongs to a new kind of source', () => {
    const style = 'https://tiles.example.org/style.json'
    expect(changes({ source_kind: 'vector_style', style_url: ` ${style}` })).toEqual({
      source_kind: 'vector_style',
      style_url: style,
      url_template: undefined,
    })
  })

  it('translates an entered address but not the stored one', () => {
    const other = 'https://tiles.example.org/{zoom}/{x}/{y}.png'
    const form = { ...emptyLayerForm('base'), url_template: `tms[3,18]:${other}` }
    expect(layerFormValues(form)).toMatchObject({
      url_template: 'https://tiles.example.org/{z}/{x}/{y}.png',
      min_zoom: 3,
      max_zoom: 18,
    })
    expect(layerFormValues({ ...form, url_template: other }, other).url_template).toBe(other)
  })

  it('sends no style address for the offline map', () => {
    const form = { ...emptyLayerForm('base'), style_url: 'https://tiles.example.org/style.json' }
    expect(layerFormValues({ ...form, source_kind: 'protomaps_offline' as const }).style_url).toBeUndefined()
  })

  it.each([
    ['raster_tiles', 'style_url', true],
    ['raster_tiles', 'url_template', false],
    ['vector_style', 'url_template', true],
    ['vector_style', 'style_url', false],
    ['protomaps_offline', 'name', false],
  ] as const)('%s with only %s set misses its address: %s', (source_kind, field, missing) => {
    expect(addressMissing({ ...emptyLayerForm('base'), source_kind, [field]: 'x' })).toBe(missing)
  })

  it('leaves out an address that was never entered', () => {
    expect(layerFormValues(emptyLayerForm('base'))).toMatchObject({ url_template: undefined, attribution: null })
  })

  it('does not send an external style address for offline maps', () => {
    expect(
      layerFormValues({
        ...emptyLayerForm('base'),
        source_kind: 'protomaps_offline',
        style_url: 'https://maps.example.org/style.json',
      }).style_url,
    ).toBeUndefined()
  })

  it('preserves hidden vector metadata on unrelated edits', () => {
    const stored = {
      ...layer,
      source_kind: 'vector_style' as const,
      url_template: undefined,
      style_url: 'https://maps.example.org/style.json',
      attribution: 'Stored credit',
      min_zoom: 18,
      max_zoom: 3,
    }
    const form = layerToForm(stored)
    expect(changedValues(layerFormValues({ ...form, name: 'Renamed' }), layerFormValues(form))).toEqual({
      name: 'Renamed',
    })
    // Left over from a temporary choice of another source.
    const touched = { ...form, attribution: 'Other', min_zoom: '1', max_zoom: '2' }
    expect(changedValues(layerFormValues(touched), layerFormValues(form))).toEqual({})
  })

  it('names what keeps a form from being saved', () => {
    const form = layerToForm(layer)
    const problems = (update: object, enabled = true) => layerFormProblems({ ...form, ...update }, layer, enabled)
    const none = { zoom: false, secret: null, any: false }
    expect(problems({})).toEqual(none)
    expect(problems({ name: ' ' })).toEqual({ ...none, any: true })
    expect(problems({ url_template: '' })).toEqual({ ...none, any: true })
    expect(problems({ url_template: 'https://tiles.example.org/{z}.png' })).toEqual({ ...none, any: true })
    expect(problems({ bounds_west: '10' })).toEqual({ ...none, any: true })
    expect(problems({ min_zoom: '9', max_zoom: '3' })).toEqual({ ...none, zoom: true, any: true })
    const keyed = { proxy_through_backend: true, auth_header: 'X-Api-Key' }
    expect(problems(keyed)).toEqual({ ...none, secret: 'secret_missing', any: true })
    expect(problems(keyed, false)).toEqual(none)
    // Fields of raster tiles do not matter for a style.
    const style = { source_kind: 'vector_style', style_url: 'https://maps.example.org/style.json' }
    expect(problems({ ...style, url_template: 'x', min_zoom: '9', max_zoom: '3', bounds_west: '10' })).toEqual(none)
    expect(problems({ ...style, style_url: '' })).toEqual({ ...none, any: true })
  })

  it('explains why deleting or sorting layers failed', () => {
    const t = ((key: string) => key) as TFunction
    const text = (status: number, json: Record<string, unknown> | undefined, action: 'delete' | 'sort') =>
      layerListError(new ApiError(status, 'raw answer', json), action, t)
    expect(text(404, { error: 'not_found' }, 'delete')).toBe('mapLayers.deletedMeanwhile')
    expect(text(422, { error: 'item_not_found' }, 'sort')).toBe('mapLayers.sortOutdated')
    expect(text(429, undefined, 'sort')).toBe('mapLayers.saveErrors.rate_limited')
    expect(text(409, { error: 'serialization_retry_exhausted' }, 'sort')).toBe('mapLayers.sortFailed')
    expect(layerListError(new Error('no connection'), 'delete', t)).toBe('mapLayers.deleteFailed')
    expect(layerSaveErrorText('key_collision', t)).toBe('mapLayers.saveErrors.key_collision')
  })

  it.each(Object.entries({ de: deLocale, en: enLocale, fr: frLocale, it: itLocale, es: esLocale }))(
    'translates host lookup failure in %s',
    async (language, resource) => {
      const translator = createInstance()
      await translator.init({ lng: language, fallbackLng: false, resources: { [language]: { translation: resource } } })
      const message = layerSaveErrorText('host_resolution_failed', translator.t.bind(translator))
      expect(message).toBe(resource.mapLayers.saveErrors.host_resolution_failed)
      expect(message).not.toBe('mapLayers.saveErrors.host_resolution_failed')
      expect(message?.length).toBeGreaterThan(20)
    },
  )

  it('resets irrelevant metadata for new vector styles without changing stored edits', () => {
    const form = {
      ...emptyLayerForm('base'),
      source_kind: 'vector_style' as const,
      style_url: 'https://maps.example.org/style.json',
      attribution: 'x'.repeat(501),
      min_zoom: '18',
      max_zoom: '3',
    }
    expect(newLayerFormValues(form)).toMatchObject({ attribution: null, min_zoom: null, max_zoom: null })
    expect(layerFormValues(form)).toMatchObject({ attribution: form.attribution, min_zoom: 18, max_zoom: 3 })
    expect(newLayerFormValues({ ...form, source_kind: 'protomaps_offline' })).toMatchObject({
      attribution: form.attribution,
      min_zoom: 18,
      max_zoom: 3,
    })
  })
})

describe('zoomLimitsInvalid', () => {
  const quadkey = 'https://tiles.example.org/{quadkey}.png'

  it('validates the submitted range, including translated limits', () => {
    const form = { ...emptyLayerForm('base'), url_template: quadkey, min_zoom: '0', max_zoom: '0' }
    expect(zoomLimitsInvalid(form, null)).toBe(true)
    expect(zoomLimitsInvalid({ ...form, max_zoom: '1' }, null)).toBe(false)
    expect(zoomLimitsInvalid({ ...form, min_zoom: '', max_zoom: '' }, null)).toBe(false)
    expect(zoomLimitsInvalid({ ...form, url_template: `tms[0]:${quadkey}`, max_zoom: '22' }, null)).toBe(true)
    expect(zoomLimitsInvalid({ ...form, url_template: layer.url_template! }, null)).toBe(false)
  })

  it('keeps an unchanged old reversed range editable when an XYZ address changes', () => {
    const stored = { ...layer, min_zoom: 12, max_zoom: 5 }
    const form = { ...layerToForm(stored), url_template: 'https://other.example.org/{z}/{x}/{y}.png' }
    expect(zoomLimitsInvalid(form, stored)).toBe(false)
    expect(zoomLimitsInvalid({ ...form, max_zoom: '4' }, stored)).toBe(true)
  })

  it('keeps an unchanged historical out-of-range value when an XYZ address changes', () => {
    const stored = { ...layer, min_zoom: 0, max_zoom: -1 }
    const form = { ...layerToForm(stored), url_template: 'https://other.example.org/{z}/{x}/{y}.png' }
    expect(zoomLimitsInvalid(form, stored)).toBe(false)
    expect(zoomLimitsInvalid({ ...form, max_zoom: '-2' }, stored)).toBe(true)
    expect(zoomLimitsInvalid({ ...form, url_template: quadkey }, stored)).toBe(true)
  })

  it('preserves unrelated legacy edits but checks address changes', () => {
    const stored = { ...layer, url_template: quadkey, min_zoom: 0, max_zoom: 0 }
    expect(zoomLimitsInvalid({ ...layerToForm(stored), name: 'Renamed' }, stored)).toBe(false)
    expect(zoomLimitsInvalid({ ...layerToForm(stored), url_template: `${quadkey}?style=topo` }, stored)).toBe(true)
    const xyz = { ...stored, url_template: layer.url_template }
    expect(zoomLimitsInvalid({ ...layerToForm(xyz), url_template: quadkey }, xyz)).toBe(true)
  })
})
