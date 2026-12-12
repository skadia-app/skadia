// Ships the document viewer (pdf.js) runtime assets with the frontend.
//
// Copies the worker, the packed character maps, the standard fonts and the
// JavaScript fallback image decoders of the pdfjs-dist version that react-pdf
// bundles to `assets/pdfjs/<version>/`, each directory with the licence files
// pdfjs-dist ships for it. The dev server serves the same paths from
// node_modules. The WebAssembly modules are left out: the Content Security
// Policy does not allow compiling them, and the viewer runs with
// `useWasm: false` (src/lib/pdfjsAssets.ts).
//
// Both the worker and the main-thread library come from the package's legacy
// build. The modern build calls recent JavaScript built-ins (Math.sumPrecise,
// Map.prototype.getOrInsertComputed, Promise.try) without fallbacks, which
// browsers in the supported range lack; there the worker fails on fonts and
// encrypted documents. The legacy build carries polyfills for them.
import fs from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import type { Plugin, Rolldown } from 'vite'
import { PDFJS_ASSETS_DIR, PDFJS_WORKER_FILE } from '../src/lib/pdfjsAssets.ts'

export interface PdfjsAsset {
  /** Absolute path of the file in the installed package. */
  source: string
  /** Path below `assets/pdfjs/<version>/`, always with forward slashes. */
  target: string
}

export interface PdfjsDist {
  dir: string
  version: string
}

/** Resolves the pdfjs-dist package that react-pdf imports (not a hoisted copy of another version). */
export function resolvePdfjsDist(frontendDir: string): PdfjsDist {
  const fromFrontend = createRequire(path.join(frontendDir, 'package.json'))
  const fromReactPdf = createRequire(fromFrontend.resolve('react-pdf/package.json'))
  const pkgPath = fromReactPdf.resolve('pdfjs-dist/package.json')
  const pkg = JSON.parse(fs.readFileSync(pkgPath, 'utf8')) as { version?: unknown }
  if (typeof pkg.version !== 'string' || !/^\d+\.\d+\.\d+$/.test(pkg.version)) {
    throw new Error(`pdfjs-dist at ${pkgPath} has no usable version`)
  }
  return { dir: path.dirname(pkgPath), version: pkg.version }
}

/** The worker of the legacy build, which is the one copied to the site. */
export function pdfjsLegacyWorker(pdfjsDir: string): string {
  return path.join(pdfjsDir, 'legacy', 'build', 'pdf.worker.min.mjs')
}

/**
 * Module aliases that send every import of pdfjs-dist (react-pdf imports the
 * package root and `pdfjs-dist/web/pdf_viewer.mjs`) to the legacy build of the
 * same installed copy, so main thread and worker share one build and version.
 */
export function pdfjsLegacyAliases(pdfjsDir: string): { find: RegExp; replacement: string }[] {
  const legacy = path.join(pdfjsDir, 'legacy')
  return [
    { find: /^pdfjs-dist$/, replacement: path.join(legacy, 'build', 'pdf.mjs') },
    { find: /^pdfjs-dist\/(build|web)\//, replacement: `${legacy}/$1/` },
  ]
}

function filesIn(dir: string): string[] {
  return fs
    .readdirSync(dir, { withFileTypes: true })
    .filter(entry => entry.isFile())
    .map(entry => entry.name)
    .sort()
}

const NOWASM_FALLBACK = /^(\w+)_nowasm_fallback\.js$/

/** Lists every file the viewer may request at runtime, plus the licence texts that cover them. */
export function listPdfjsAssets(pdfjsDir: string): PdfjsAsset[] {
  const assets: PdfjsAsset[] = [
    { source: pdfjsLegacyWorker(pdfjsDir), target: PDFJS_WORKER_FILE },
    { source: path.join(pdfjsDir, 'LICENSE'), target: 'LICENSE' },
  ]
  for (const sub of ['cmaps', 'standard_fonts']) {
    for (const name of filesIn(path.join(pdfjsDir, sub))) {
      assets.push({ source: path.join(pdfjsDir, sub, name), target: `${sub}/${name}` })
    }
  }
  const wasmDir = path.join(pdfjsDir, 'wasm')
  const wasmFiles = new Set(filesIn(wasmDir))
  for (const name of wasmFiles) {
    const match = NOWASM_FALLBACK.exec(name)
    if (!match) continue
    const decoder = match[1].toUpperCase()
    assets.push({ source: path.join(wasmDir, name), target: `wasm/${name}` })
    for (const licence of [`LICENSE_${decoder}`, `LICENSE_PDFJS_${decoder}`]) {
      if (!wasmFiles.has(licence)) {
        throw new Error(`pdfjs-dist ships ${name} without ${licence}`)
      }
      assets.push({ source: path.join(wasmDir, licence), target: `wasm/${licence}` })
    }
  }
  for (const asset of assets) {
    if (!fs.statSync(asset.source, { throwIfNoEntry: false })?.isFile()) {
      throw new Error(`pdfjs-dist asset missing: ${asset.source}`)
    }
  }
  return assets
}

const DEV_CONTENT_TYPES: Record<string, string> = {
  '.js': 'text/javascript; charset=utf-8',
  '.bcmap': 'application/octet-stream',
  '.pfb': 'application/x-font-type1',
  '.ttf': 'font/ttf',
}

/**
 * JavaScript module ids of the viewer library: react-pdf and pdfjs-dist. Its
 * style sheets (react-pdf's text and annotation layers) do not count: they
 * change no globals, and the CSS build may place them with other styles.
 */
export const PDFJS_MODULE_ID = /[\\/]node_modules[\\/](?:react-pdf|pdfjs-dist)[\\/][^?#]*\.[cm]?js(?:[?#].*)?$/

const MODULE_PRELOAD = /<link\b[^>]*\brel=["']?modulepreload\b[^>]*>/gi
const HREF = /\bhref=["']?([^"'\s>]+)/i

/**
 * Checks that the viewer library stays out of the code every page loads. The
 * library and its polyfills (which change globals such as JSON and Set) may
 * only arrive through the preview's dynamic import, so no chunk holding them
 * may be reachable from an entry through static imports or be preloaded by
 * an HTML page. Returns one message per violation; an empty list also
 * requires that the bundle holds the library at all, so a renamed package
 * cannot turn the check into a no-op.
 */
export function eagerPdfjsChunkErrors(bundle: Rolldown.OutputBundle, base = '/'): string[] {
  const chunks = Object.values(bundle).filter(output => output.type === 'chunk')
  const pdfjsChunks = new Set(
    chunks.filter(chunk => chunk.moduleIds.some(id => PDFJS_MODULE_ID.test(id))).map(chunk => chunk.fileName),
  )
  if (pdfjsChunks.size === 0) return ['no chunk contains react-pdf or pdfjs-dist']

  const errors: string[] = []
  const byName = new Map(chunks.map(chunk => [chunk.fileName, chunk]))
  const eager = new Set<string>()
  const pending = chunks.filter(chunk => chunk.isEntry).map(chunk => chunk.fileName)
  while (pending.length > 0) {
    const name = pending.pop() as string
    if (eager.has(name)) continue
    eager.add(name)
    pending.push(...(byName.get(name)?.imports ?? []))
  }
  for (const name of pdfjsChunks) {
    if (eager.has(name)) errors.push(`${name} is statically imported by an entry chunk`)
  }
  for (const output of Object.values(bundle)) {
    if (output.type !== 'asset' || !output.fileName.endsWith('.html')) continue
    const html = typeof output.source === 'string' ? output.source : new TextDecoder().decode(output.source)
    for (const [link] of html.matchAll(MODULE_PRELOAD)) {
      const href = HREF.exec(link)?.[1]
      const target = href === undefined ? null : bundleFileForHref(href, output.fileName, base)
      if (target && pdfjsChunks.has(target)) errors.push(`${output.fileName} preloads ${target}`)
    }
  }
  return errors
}

/**
 * The bundle file an href in the HTML page `htmlFile` points to, resolved
 * like the browser does for the app served under `base` (Vite's `base`:
 * '/', '/x/', './' or an absolute URL); null when it points elsewhere.
 */
export function bundleFileForHref(href: string, htmlFile: string, base: string): string | null {
  const baseUrl = new URL(base, 'http://bundle.invalid/')
  const url = new URL(href, new URL(htmlFile, baseUrl))
  if (url.origin !== baseUrl.origin || !url.pathname.startsWith(baseUrl.pathname)) return null
  const file = url.pathname.slice(baseUrl.pathname.length)
  try {
    return decodeURIComponent(file)
  } catch {
    return file
  }
}

export function pdfjsAssetsPlugin(frontendDir: string): Plugin {
  const { dir, version } = resolvePdfjsDist(frontendDir)
  const prefix = `${PDFJS_ASSETS_DIR}/${version}/`
  let assets: PdfjsAsset[] | null = null
  let base = '/'
  const getAssets = () => {
    assets ??= listPdfjsAssets(dir)
    return assets
  }

  return {
    name: 'skadia-pdfjs-assets',
    config() {
      return { resolve: { alias: pdfjsLegacyAliases(dir) } }
    },
    configResolved(config) {
      base = config.base
    },
    configureServer(server) {
      server.middlewares.use(`/${prefix}`, (req, res, next) => {
        let rel: string
        try {
          rel = decodeURIComponent((req.url ?? '').split('?')[0]).replace(/^\/+/, '')
        } catch (err) {
          if (!(err instanceof URIError)) throw err
          res.statusCode = 400
          res.end()
          return
        }
        const asset = getAssets().find(a => a.target === rel)
        if (!asset) {
          next()
          return
        }
        res.setHeader('Content-Type', DEV_CONTENT_TYPES[path.extname(rel)] ?? 'text/plain; charset=utf-8')
        fs.createReadStream(asset.source).pipe(res)
      })
    },
    generateBundle() {
      for (const asset of getAssets()) {
        this.emitFile({ type: 'asset', fileName: `${prefix}${asset.target}`, source: fs.readFileSync(asset.source) })
      }
    },
    // After writing, the bundle also holds the HTML pages with their preload links.
    writeBundle(_options, bundle) {
      const errors = eagerPdfjsChunkErrors(bundle, base)
      if (errors.length > 0) {
        this.error(`the document viewer must load only with the preview:\n${errors.join('\n')}`)
      }
    },
  }
}
