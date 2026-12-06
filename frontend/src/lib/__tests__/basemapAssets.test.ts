import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { layers, namedFlavor } from '@protomaps/basemaps'
import { describe, expect, it } from 'vitest'
import {
  BASEMAP_ASSETS_VERSION,
  BASEMAP_FONTSTACKS,
  BASEMAP_SPRITE_FLAVORS,
  BASEMAP_SPRITE_VERSION,
  basemapGlyphsUrl,
  basemapSpriteUrl,
} from '@/lib/generatedBasemapAssets'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const FRONTEND_DIR = path.resolve(__dirname, '../../..')

interface BasemapAssetsManifest {
  version: string
  upstreamRepo: string
  commit: string
  spriteVersion: string
  spriteFlavors: string[]
  fontstacks: string[]
  fontsLicenseSha256: string
  fonts: Record<string, Record<string, string>>
  sprites: Record<string, Record<'1x' | '2x', Record<'json' | 'png', string>>>
}

function readManifest(): BasemapAssetsManifest {
  return JSON.parse(fs.readFileSync(path.join(FRONTEND_DIR, 'basemap-assets.manifest.json'), 'utf8'))
}

/**
 * Recursively collects every fontstack name emitted by MapLibre `text-font`
 * properties, including `["literal", [...]]` arrays inside conditional
 * expressions and nested `text-field` format overrides.
 */
function collectTextFonts(node: unknown, out: Set<string>, inTextFont = false): void {
  if (Array.isArray(node)) {
    if (inTextFont) {
      if (node.length === 2 && node[0] === 'literal' && Array.isArray(node[1])) {
        for (const item of node[1]) {
          if (typeof item === 'string') out.add(item)
        }
        return
      }
      if (node.length > 0 && node.every(item => typeof item === 'string')) {
        for (const item of node) out.add(item)
        return
      }
      // MapLibre expression (e.g. ["case", cond, ["literal", [...]], ...]):
      // only recurse into literal branches so condition arrays like ["get", "min_zoom"]
      // are never mistaken for font names.
      for (let i = 1; i < node.length; i++) {
        const child = node[i]
        if (Array.isArray(child) && child[0] === 'literal' && Array.isArray(child[1])) {
          for (const item of child[1]) {
            if (typeof item === 'string') out.add(item)
          }
        } else if (Array.isArray(child)) {
          collectTextFonts(child, out, false)
        }
      }
      return
    }
    for (const item of node) {
      collectTextFonts(item, out, false)
    }
    return
  }

  if (node && typeof node === 'object') {
    for (const [key, value] of Object.entries(node as Record<string, unknown>)) {
      collectTextFonts(value, out, key === 'text-font')
    }
  }
}

describe('basemap assets manifest and @protomaps/basemaps consistency', () => {
  const manifest = readManifest()

  it('keeps generatedBasemapAssets.ts synchronized with basemap-assets.manifest.json', () => {
    expect(BASEMAP_ASSETS_VERSION).toBe(manifest.version)
    expect(BASEMAP_SPRITE_VERSION).toBe(manifest.spriteVersion)
    expect([...BASEMAP_SPRITE_FLAVORS]).toEqual(manifest.spriteFlavors)
    expect([...BASEMAP_FONTSTACKS]).toEqual(manifest.fontstacks)
    expect(manifest.fontsLicenseSha256).toMatch(/^[0-9a-f]{64}$/)
  })

  it('pins @protomaps/basemaps to an exact version in package.json', () => {
    const pkg = JSON.parse(fs.readFileSync(path.join(FRONTEND_DIR, 'package.json'), 'utf8')) as {
      dependencies: Record<string, string>
    }
    expect(pkg.dependencies['@protomaps/basemaps']).toMatch(/^\d+\.\d+\.\d+$/)
  })

  it('ships every fontstack emitted by @protomaps/basemaps across all flavors and app languages', () => {
    const flavors = ['light', 'dark', 'white', 'grayscale', 'black'] as const
    const langs = ['de', 'en', 'fr', 'it', 'es'] as const
    const emittedFonts = new Set<string>()

    for (const flavor of flavors) {
      for (const lang of langs) {
        const layerSpecs = layers('protomaps', namedFlavor(flavor), { lang })
        for (const layerSpec of layerSpecs) {
          collectTextFonts(layerSpec.layout, emittedFonts)
        }
      }
    }

    expect(emittedFonts.size).toBeGreaterThanOrEqual(4)
    for (const fontstack of emittedFonts) {
      expect(manifest.fontstacks, `missing fontstack ${fontstack} in manifest`).toContain(fontstack)
      expect(manifest.fonts[fontstack]?.['0-255']).toMatch(/^[0-9a-f]{64}$/)
    }
  })

  it('matches the sprite version expected by @protomaps/basemaps', () => {
    const upstreamGenerator = fs.readFileSync(
      path.join(FRONTEND_DIR, 'node_modules/@protomaps/basemaps/src/generate_style.ts'),
      'utf8',
    )
    const match = upstreamGenerator.match(/sprites\/(v\d+)\//)
    expect(match?.[1]).toBe(manifest.spriteVersion)

    for (const flavor of ['light', 'dark'] as const) {
      for (const scale of ['1x', '2x'] as const) {
        expect(manifest.sprites[flavor]?.[scale]?.json).toMatch(/^[0-9a-f]{64}$/)
        expect(manifest.sprites[flavor]?.[scale]?.png).toMatch(/^[0-9a-f]{64}$/)
      }
    }
  })

  it('builds versioned same-origin glyph and sprite URLs', () => {
    expect(basemapGlyphsUrl('https://maps.example.test/')).toBe(
      `https://maps.example.test/basemap-assets/${BASEMAP_ASSETS_VERSION}/fonts/{fontstack}/{range}.pbf`,
    )
    expect(basemapSpriteUrl('https://maps.example.test', 'dark')).toBe(
      `https://maps.example.test/basemap-assets/${BASEMAP_ASSETS_VERSION}/sprites/${BASEMAP_SPRITE_VERSION}/dark`,
    )
  })
})
