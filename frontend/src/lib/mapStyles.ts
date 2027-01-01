// frontend/src/lib/mapStyles.ts
//
// Exports the buildLayerStyle() API for converting a map_layers DB row into a
// MapLibre StyleSpecification. Consumers MUST use useMapLayers() — never
// import MapLayer objects from outside that hook.
import { layers as basemapLayers, namedFlavor } from '@protomaps/basemaps'
import type { StyleSpecification } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import type { Capabilities } from '@/api/routes'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { type BasemapSpriteFlavor, basemapGlyphsUrl, basemapSpriteUrl } from '@/lib/generatedBasemapAssets'
import { buildRasterSource, mapLayerId } from '@/lib/mapLayerSource'

// Single source-of-truth: Capabilities is defined in routes.ts with an open
// index signature so future backend capability keys compile without casting.
export type { Capabilities } from '@/api/routes'

export type SupportedBasemapLang = 'de' | 'en' | 'fr' | 'it' | 'es'

const SUPPORTED_BASEMAP_LANGS: ReadonlySet<string> = new Set<SupportedBasemapLang>(['de', 'en', 'fr', 'it', 'es'])

export const DEFAULT_OFFLINE_ATTRIBUTION =
  '<a href="https://protomaps.com">Protomaps</a> &copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>'

export interface BuildLayerStyleOptions {
  /** Visual flavor for the offline vector basemap ('light' | 'dark'). Defaults to 'light'. */
  flavor?: BasemapSpriteFlavor
  /** Preferred label language (regional codes like 'de-CH' are reduced to 'de'). Defaults to 'en'. */
  lang?: string
  /** Origin override (primarily for tests). Defaults to window.location.origin. */
  origin?: string
}

/**
 * Normalizes a BCP-47 language tag (e.g. `de-CH`, `fr_FR`) to one of the five
 * supported Skadia basemap languages, falling back to `en`.
 */
export function normalizeBasemapLang(lang?: string): SupportedBasemapLang {
  if (!lang) return 'en'
  const base = lang.trim().toLowerCase().split(/[-_]/)[0]
  return SUPPORTED_BASEMAP_LANGS.has(base) ? (base as SupportedBasemapLang) : 'en'
}

/** Convert backend opacity (0–100, integer) to MapLibre paint opacity (0.0–1.0). */
export function opacityPercentToFloat(n: number): number {
  return Math.max(0, Math.min(100, n)) / 100
}

function resolveOrigin(override?: string): string {
  const raw = override ?? (typeof window !== 'undefined' ? window.location.origin : '')
  return raw.replace(/\/+$/, '')
}

/**
 * Build a MapLibre StyleSpecification (or style URL string) for a given map_layers row.
 * Returns either a Style URL string (for vector_style) or an inline StyleSpecification
 * object (for raster_tiles / protomaps_offline).
 */
export function buildLayerStyle(
  layer: MapLayer,
  caps: Capabilities,
  options?: BuildLayerStyleOptions,
): StyleSpecification | string {
  if (layer.requires_capability && !featureAvailable(caps, layer.requires_capability)) {
    throw new Error(`capability_missing:${layer.requires_capability}`)
  }
  const origin = resolveOrigin(options?.origin)

  switch (layer.source_kind) {
    case 'radar_composite':
      throw new Error('Radar is only available as an overlay')
    case 'raster_tiles': {
      const source = buildRasterSource(layer)
      const id = mapLayerId(layer)
      return {
        version: 8,
        glyphs: basemapGlyphsUrl(origin),
        sources: source ? { [id]: source } : {},
        layers: source ? [{ id, type: 'raster', source: id }] : [],
      }
    }
    case 'vector_style':
      // MapLibre accepts a URL string as a style; keeps its own glyph source.
      return layer.style_url!
    case 'protomaps_offline': {
      const flavor: BasemapSpriteFlavor = options?.flavor === 'dark' ? 'dark' : 'light'
      const lang = normalizeBasemapLang(options?.lang)
      const attribution = layer.attribution?.trim() ? layer.attribution : DEFAULT_OFFLINE_ATTRIBUTION
      return {
        version: 8,
        glyphs: basemapGlyphsUrl(origin),
        sprite: basemapSpriteUrl(origin, flavor),
        sources: {
          protomaps: {
            type: 'vector',
            url: `${origin}/api/v1/tiles/basemap`,
            attribution,
          },
        },
        layers: basemapLayers('protomaps', namedFlavor(flavor), { lang }) as StyleSpecification['layers'],
      }
    }
  }
}

/** String key identifying a base layer (matches map_layers.key). */
export type BaseStyle = string
