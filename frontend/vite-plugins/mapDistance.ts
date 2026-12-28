import { createHash } from 'node:crypto'
import path from 'node:path'
import type { Plugin } from 'vite'

// Only the two reviewed distribution files may be rewritten. An update
// must recheck the binding and the function boundaries before it can ship.
const entries = {
  'maplibre-gl.mjs': ['wd', '1ce86186e195e19e7c85ca7245183b3d939bd41d393b2345ba77361ddee72361'],
  'maplibre-gl-worker.mjs': ['Oo', 'a91089b307ec3905be56540fae3468c0ac9e75e603c117d87219424a829922c9'],
} as const
const replacement = '/src/lib/segmentDistanceSquared.ts'

export function replaceDistance(file: keyof typeof entries, source: string) {
  const [binding, hash] = entries[file]
  if (createHash('sha256').update(source).digest('hex') !== hash)
    throw new Error('Map distribution changed. Review both distance calculations.')
  const declaration = 'function ' + binding + '('
  const begin = source.indexOf(declaration)
  const end = source.indexOf('}', begin) + 1
  if (begin < 0 || source.lastIndexOf(declaration) !== begin || end <= begin || !source.startsWith('function ', end))
    throw new Error('Unexpected map function boundary')
  return (
    `import {segmentDistanceSquared as ${binding}} from "${replacement}";\n` +
    source.slice(0, begin) +
    source.slice(end)
  )
}

export function mapDistance(root: string) {
  const targets = new Map(
    (Object.keys(entries) as (keyof typeof entries)[]).map(file => [
      path.join(root, 'node_modules/maplibre-gl/dist', file),
      file,
    ]),
  )
  const seen = new Set<string>()
  function plugin(main: boolean): Plugin {
    return {
      name: 'skadia-map-distance',
      apply: 'build',
      enforce: 'pre',
      buildStart() {
        if (main) seen.clear()
      },
      transform(code, id) {
        const file = targets.get(id)
        if (!file) return
        return replaceDistance(file, code)
      },
      generateBundle(_, bundle) {
        const modules = Object.values(bundle).flatMap(output =>
          output.type === 'chunk'
            ? Object.entries(output.modules)
                .filter(([, m]) => m.renderedLength > 0)
                .map(([id]) => id)
            : [],
        )
        for (const id of modules) {
          if (!targets.has(id)) continue
          if (!modules.includes(path.join(root, replacement)))
            throw new Error('Missing segment distance implementation')
          seen.add(id)
        }
        if (main && seen.size !== targets.size) throw new Error('Expected both map distance replacements')
      },
    }
  }
  return { main: plugin(true), worker: () => plugin(false) }
}
