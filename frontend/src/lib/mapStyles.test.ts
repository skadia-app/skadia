import type { StyleSpecification } from 'maplibre-gl'
import { describe, expect, it } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { BASEMAP_ASSETS_VERSION, BASEMAP_SPRITE_VERSION } from '@/lib/generatedBasemapAssets'
import {
  DEFAULT_OFFLINE_ATTRIBUTION,
  buildLayerStyle,
  expandSwitch,
  normalizeBasemapLang,
  opacityPercentToFloat,
} from './mapStyles'

const baseLayer = (overrides: Partial<MapLayer>): MapLayer => ({
  id: 1,
  key: 'osm',
  role: 'base',
  name: 'OSM',
  source_kind: 'raster_tiles',
  url_template: 'https://tile.example.org/{z}/{x}/{y}.png',
  default_opacity: 100,
  is_system: true,
  enabled: true,
  sort_order: 0,
  proxy_through_backend: false,
  created_at: '2026-04-26T00:00:00Z',
  updated_at: '2026-04-26T00:00:00Z',
  ...overrides,
})

describe('opacityPercentToFloat', () => {
  it('maps 0..100 to 0..1', () => {
    expect(opacityPercentToFloat(0)).toBe(0)
    expect(opacityPercentToFloat(50)).toBe(0.5)
    expect(opacityPercentToFloat(100)).toBe(1)
  })
  it('clamps out-of-range values', () => {
    expect(opacityPercentToFloat(-5)).toBe(0)
    expect(opacityPercentToFloat(150)).toBe(1)
  })
})

describe('expandSwitch', () => {
  it('returns single template when no switch', () => {
    expect(expandSwitch('https://t.example.org/{z}/{x}/{y}.png')).toEqual(['https://t.example.org/{z}/{x}/{y}.png'])
  })
  it('expands a,b,c subdomains', () => {
    const out = expandSwitch('https://{switch:a,b,c}.tile.example.org/{z}/{x}/{y}.png')
    expect(out).toHaveLength(3)
    expect(out[0]).toBe('https://a.tile.example.org/{z}/{x}/{y}.png')
    expect(out[2]).toBe('https://c.tile.example.org/{z}/{x}/{y}.png')
  })
  it('expands multi-char tokens (matches backend reSwitch regex)', () => {
    // Backend reSwitch: [a-z0-9]+(?:,[a-z0-9]+)* — multi-char tokens must work
    const out = expandSwitch('https://tiles.example.org/{switch:q1,q2,q3}/{z}/{x}/{y}.png')
    expect(out).toHaveLength(3)
    expect(out[0]).toBe('https://tiles.example.org/q1/{z}/{x}/{y}.png')
    expect(out[1]).toBe('https://tiles.example.org/q2/{z}/{x}/{y}.png')
    expect(out[2]).toBe('https://tiles.example.org/q3/{z}/{x}/{y}.png')
  })
})

describe('normalizeBasemapLang', () => {
  it('normalizes regional language tags and falls back to en', () => {
    expect(normalizeBasemapLang('de-CH')).toBe('de')
    expect(normalizeBasemapLang('fr_FR')).toBe('fr')
    expect(normalizeBasemapLang('IT')).toBe('it')
    expect(normalizeBasemapLang('es-MX')).toBe('es')
    expect(normalizeBasemapLang('en-US')).toBe('en')
    expect(normalizeBasemapLang('ja-JP')).toBe('en')
    expect(normalizeBasemapLang(undefined)).toBe('en')
  })
})

describe('buildLayerStyle', () => {
  it('builds raster_tiles style with local glyphs, attribution, and min/max zoom', () => {
    const origin = 'https://skadia.local'
    const style = buildLayerStyle(
      baseLayer({ min_zoom: 1, max_zoom: 18, attribution: '&copy; OSM' }),
      {},
      { origin },
    ) as StyleSpecification
    const source = style.sources.osm as { tiles: string[]; attribution: string; minzoom?: number; maxzoom?: number }
    expect(source.tiles[0]).toContain('https://tile.example.org/')
    expect(source.attribution).toBe('&copy; OSM')
    expect(source.minzoom).toBe(1)
    expect(source.maxzoom).toBe(18)
    expect(style.glyphs).toBe(`${origin}/basemap-assets/${BASEMAP_ASSETS_VERSION}/fonts/{fontstack}/{range}.pbf`)
  })

  it('omits minzoom/maxzoom when not set', () => {
    const style = buildLayerStyle(baseLayer({}), {}) as StyleSpecification
    const source = style.sources.osm as { minzoom?: number; maxzoom?: number }
    expect(source.minzoom).toBeUndefined()
    expect(source.maxzoom).toBeUndefined()
  })

  it('returns style URL for vector_style', () => {
    const style = buildLayerStyle(
      baseLayer({ source_kind: 'vector_style', url_template: undefined, style_url: '/style.json' }),
      { offline_map: true },
    )
    expect(style).toBe('/style.json')
  })

  it('builds a complete same-origin StyleSpecification for protomaps_offline', () => {
    const origin = 'https://skadia.lan:8443'
    const lightStyle = buildLayerStyle(
      baseLayer({
        key: 'offline',
        source_kind: 'protomaps_offline',
        url_template: undefined,
        attribution: DEFAULT_OFFLINE_ATTRIBUTION,
      }),
      { offline_map: true },
      { flavor: 'light', lang: 'de-CH', origin },
    ) as StyleSpecification

    expect(lightStyle.version).toBe(8)
    expect(lightStyle.glyphs).toBe(`${origin}/basemap-assets/${BASEMAP_ASSETS_VERSION}/fonts/{fontstack}/{range}.pbf`)
    expect(lightStyle.sprite).toBe(
      `${origin}/basemap-assets/${BASEMAP_ASSETS_VERSION}/sprites/${BASEMAP_SPRITE_VERSION}/light`,
    )
    const src = lightStyle.sources.protomaps as { type: string; url: string; attribution: string }
    expect(src.type).toBe('vector')
    expect(src.url).toBe(`${origin}/api/v1/tiles/basemap`)
    expect(src.attribution).toBe(DEFAULT_OFFLINE_ATTRIBUTION)
    expect(lightStyle.layers.length).toBeGreaterThan(20)

    // Ensure no external URLs appear anywhere in the offline style specification
    // (attribution links are HTML strings inside sources.protomaps.attribution, not resource URLs).
    expect(new URL(lightStyle.glyphs!).origin).toBe(origin)
    expect(new URL(lightStyle.sprite as string).origin).toBe(origin)
    expect(new URL(src.url).origin).toBe(origin)
    // German label expression should reference name:de.
    expect(JSON.stringify(lightStyle.layers)).toContain('name:de')

    // Dark flavor switches sprite and background paint, and empty attribution uses default.
    const darkStyle = buildLayerStyle(
      baseLayer({
        key: 'offline',
        source_kind: 'protomaps_offline',
        url_template: undefined,
        attribution: '',
      }),
      { offline_map: true },
      { flavor: 'dark', lang: 'fr-CA', origin },
    ) as StyleSpecification
    expect(darkStyle.sprite).toBe(
      `${origin}/basemap-assets/${BASEMAP_ASSETS_VERSION}/sprites/${BASEMAP_SPRITE_VERSION}/dark`,
    )
    expect((darkStyle.sources.protomaps as { attribution: string }).attribution).toBe(DEFAULT_OFFLINE_ATTRIBUTION)
    expect(JSON.stringify(darkStyle.layers)).toContain('name:fr')
    expect(darkStyle.layers).not.toEqual(lightStyle.layers)
  })

  it('throws when requires_capability missing from caps', () => {
    expect(() => buildLayerStyle(baseLayer({ requires_capability: 'offline_map' }), {})).toThrow(/capability_missing/)
  })

  it('passes when requires_capability is present and true in caps', () => {
    expect(() =>
      buildLayerStyle(baseLayer({ requires_capability: 'offline_map' }), { offline_map: true }),
    ).not.toThrow()
  })

  it('passes when requires_capability is available only in feature state', () => {
    expect(() =>
      buildLayerStyle(baseLayer({ requires_capability: 'offline_map' }), {
        features: {
          offline_map: { configured: true, available: true },
        },
      }),
    ).not.toThrow()
  })
})
