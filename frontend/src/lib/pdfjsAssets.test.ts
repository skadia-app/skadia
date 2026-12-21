import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { describe, expect, it } from 'vitest'

import { coreVersion } from '../../vite-plugins/legal/embedded'
import type { Rolldown } from 'vite'
import {
  bundleFileForHref,
  eagerPdfjsChunkErrors,
  listPdfjsAssets,
  pdfjsAssetsPlugin,
  pdfjsLegacyAliases,
  pdfjsLegacyWorker,
  resolvePdfjsDist,
} from '../../vite-plugins/pdfjsAssets'
import { PDFJS_WORKER_FILE, pdfjsAssetsBase, pdfjsDocumentOptions, pdfjsWorkerSrc } from './pdfjsAssets'

const require = createRequire(path.join(process.cwd(), 'package.json'))
const pdfjs = resolvePdfjsDist(process.cwd())
const assets = listPdfjsAssets(pdfjs.dir)
const targets = new Set(assets.map(a => a.target))
const workerSource = readFileSync(pdfjsLegacyWorker(pdfjs.dir), 'utf8')

describe('document viewer assets', () => {
  it('serves worker and data files from the own origin only', () => {
    const base = pdfjsAssetsBase('1.2.3')
    expect(base).toBe('/assets/pdfjs/1.2.3/')
    expect(pdfjsWorkerSrc('1.2.3')).toBe(`${base}${PDFJS_WORKER_FILE}`)
    const options = pdfjsDocumentOptions('1.2.3')
    for (const url of [options.cMapUrl, options.standardFontDataUrl, options.wasmUrl]) {
      expect(url.startsWith(base)).toBe(true)
      expect(url.endsWith('/')).toBe(true)
    }
    // Compiling WebAssembly needs an eval allowance the policy does not grant.
    expect(options.useWasm).toBe(false)
    expect(options.cMapPacked).toBe(true)
  })

  it('ships the worker with a JavaScript file extension', () => {
    expect(PDFJS_WORKER_FILE.endsWith('.js')).toBe(true)
    expect(targets.has(PDFJS_WORKER_FILE)).toBe(true)
    expect(targets.has('LICENSE')).toBe(true)
  })

  it('ships the worker of the legacy build', () => {
    const worker = assets.find(a => a.target === PDFJS_WORKER_FILE)
    expect(worker?.source).toBe(path.join(pdfjs.dir, 'legacy', 'build', 'pdf.worker.min.mjs'))
    // The legacy worker bundles polyfills (core-js) for the built-ins the
    // modern one expects natively; the modern worker has none.
    expect(workerSource.includes('CoreJS Company')).toBe(true)
  })

  it('binds both legacy builds to the same reviewed polyfill text', () => {
    const version = coreVersion([
      workerSource,
      readFileSync(path.join(pdfjs.dir, 'legacy/build/pdf.mjs'), 'utf8'),
      readFileSync(path.join(pdfjs.dir, 'legacy/web/pdf_viewer.mjs'), 'utf8'),
    ])
    const rules = JSON.parse(readFileSync('legal/embedded/rules.json', 'utf8')) as {
      part: string
      version: string
      texts: string[]
    }[]
    const texts = JSON.parse(readFileSync('legal/embedded/texts.json', 'utf8'))
    const rule = rules.find(r => r.part === 'core-js' && r.version === version)
    expect(texts[rule?.texts[0] ?? '']).toContain('CoreJS Company')
    expect(() => coreVersion([workerSource, ''])).toThrow()
    expect(() => coreVersion([workerSource, 'core-js/blob/v0.0.1/LICENSE'])).toThrow()
    expect(() => coreVersion([workerSource + ' core-js/blob/v0.0.1/LICENSE'])).toThrow()
  })

  it('resolves every pdfjs-dist import of react-pdf to the legacy build', () => {
    const aliases = pdfjsLegacyAliases(pdfjs.dir)
    const reactPdfDist = path.join(path.dirname(require.resolve('react-pdf/package.json')), 'dist')
    const specifiers = new Set(
      readdirSync(reactPdfDist)
        .filter(name => name.endsWith('.js'))
        .flatMap(name =>
          [...readFileSync(path.join(reactPdfDist, name), 'utf8').matchAll(/['"](pdfjs-dist(?:\/[^'"]*)?)['"]/g)].map(
            m => m[1],
          ),
        ),
    )
    expect(specifiers).toContain('pdfjs-dist')
    for (const specifier of specifiers) {
      const alias = aliases.find(a => a.find.test(specifier))
      expect(alias, specifier).toBeDefined()
      const target = specifier.replace(alias!.find, alias!.replacement)
      expect(target.startsWith(path.join(pdfjs.dir, 'legacy') + path.sep), specifier).toBe(true)
      expect(existsSync(target), target).toBe(true)
    }
  })

  it('registers the legacy aliases with the build', () => {
    const plugin = pdfjsAssetsPlugin(process.cwd())
    const config = (plugin.config as () => { resolve: { alias: { find: RegExp; replacement: string }[] } })()
    expect(config.resolve.alias).toEqual(pdfjsLegacyAliases(pdfjs.dir))
  })

  it('ships every packed character map with its licence', () => {
    const cmaps = readdirSync(path.join(pdfjs.dir, 'cmaps')).filter(n => n.endsWith('.bcmap'))
    expect(cmaps.length).toBeGreaterThan(100)
    for (const name of cmaps) expect(targets.has(`cmaps/${name}`)).toBe(true)
    expect(targets.has('cmaps/LICENSE')).toBe(true)
  })

  it('ships every standard font the worker can request, with licences', () => {
    const referenced = new Set(workerSource.match(/[\w-]+\.(?:pfb|ttf)(?=")/g) ?? [])
    expect(referenced.size).toBeGreaterThan(5)
    for (const name of referenced) expect(targets.has(`standard_fonts/${name}`)).toBe(true)
    for (const licence of readdirSync(path.join(pdfjs.dir, 'standard_fonts')).filter(n => n.startsWith('LICENSE'))) {
      expect(targets.has(`standard_fonts/${licence}`)).toBe(true)
    }
  })

  it('ships the JavaScript fallback decoders the worker imports, but no WebAssembly', () => {
    const fallbacks = [...workerSource.matchAll(/_noWasmFilename="([^"]+)"/g)].map(m => m[1])
    expect(fallbacks.length).toBeGreaterThan(0)
    for (const name of fallbacks) expect(targets.has(`wasm/${name}`)).toBe(true)
    expect(targets.has('wasm/LICENSE_OPENJPEG')).toBe(true)
    expect(targets.has('wasm/LICENSE_PDFJS_OPENJPEG')).toBe(true)
    expect([...targets].filter(t => t.endsWith('.wasm'))).toEqual([])
  })
})

describe('document viewer loading', () => {
  const chunk = (fileName: string, opts: { entry?: boolean; imports?: string[]; modules?: string[] } = {}) =>
    ({
      type: 'chunk',
      fileName,
      isEntry: opts.entry ?? false,
      imports: opts.imports ?? [],
      dynamicImports: [],
      moduleIds: opts.modules ?? [],
    }) as unknown as Rolldown.OutputChunk
  const html = (source: string) =>
    ({ type: 'asset', fileName: 'index.html', source }) as unknown as Rolldown.OutputAsset
  const bundleOf = (...outputs: (Rolldown.OutputChunk | Rolldown.OutputAsset)[]) =>
    Object.fromEntries(outputs.map(o => [o.fileName, o])) as Rolldown.OutputBundle
  const viewer = chunk('assets/viewer.js', {
    modules: ['/app/node_modules/react-pdf/dist/index.js', '/app/node_modules/pdfjs-dist/legacy/build/pdf.mjs'],
  })
  const page = '<script type="module" src="/assets/index.js"></script>'

  it('accepts a viewer chunk that only a dynamic import reaches', () => {
    const entry = chunk('assets/index.js', { entry: true, imports: ['assets/vendor.js'] })
    expect(eagerPdfjsChunkErrors(bundleOf(entry, chunk('assets/vendor.js'), viewer, html(page)))).toEqual([])
  })

  it('rejects a viewer chunk that an entry imports statically, also indirectly', () => {
    const entry = chunk('assets/index.js', { entry: true, imports: ['assets/vendor.js'] })
    const vendor = chunk('assets/vendor.js', { imports: ['assets/viewer.js'] })
    expect(eagerPdfjsChunkErrors(bundleOf(entry, vendor, viewer, html(page)))).toEqual([
      'assets/viewer.js is statically imported by an entry chunk',
    ])
  })

  it('rejects an HTML page that preloads the viewer chunk', () => {
    const entry = chunk('assets/index.js', { entry: true })
    const preload = `${page}<link rel="modulepreload" crossorigin href="/assets/viewer.js">`
    expect(eagerPdfjsChunkErrors(bundleOf(entry, viewer, html(preload)))).toEqual([
      'index.html preloads assets/viewer.js',
    ])
  })

  it('fails when no chunk holds the viewer, so the check cannot pass by accident', () => {
    const entry = chunk('assets/index.js', { entry: true })
    expect(eagerPdfjsChunkErrors(bundleOf(entry, html(page)))).toEqual(['no chunk contains react-pdf or pdfjs-dist'])
  })

  it('resolves preload links against the configured base', () => {
    const entry = chunk('assets/index.js', { entry: true })
    const underX = `<link rel="modulepreload" crossorigin href="/x/assets/viewer.js">`
    expect(eagerPdfjsChunkErrors(bundleOf(entry, viewer, html(underX)), '/x/')).toEqual([
      'index.html preloads assets/viewer.js',
    ])
    const relative = `<link rel="modulepreload" href="./assets/viewer.js">`
    expect(eagerPdfjsChunkErrors(bundleOf(entry, viewer, html(relative)), './')).toEqual([
      'index.html preloads assets/viewer.js',
    ])
    // A link outside the base is not a file of this bundle.
    expect(bundleFileForHref('/other/assets/viewer.js', 'index.html', '/x/')).toBeNull()
    expect(bundleFileForHref('https://cdn.example/x/assets/a.js', 'index.html', 'https://cdn.example/x/')).toBe(
      'assets/a.js',
    )
  })

  it('counts only the JavaScript modules of the viewer, not its style sheets', () => {
    const styles = [
      '/app/node_modules/react-pdf/dist/Page/TextLayer.css',
      '/app/node_modules/pdfjs-dist/web/pdf_viewer.css',
    ]
    const entry = chunk('assets/index.js', { entry: true, modules: ['/app/src/main.tsx', ...styles] })
    expect(eagerPdfjsChunkErrors(bundleOf(entry, viewer, html(page)))).toEqual([])
    expect(eagerPdfjsChunkErrors(bundleOf(entry, html(page)))).toEqual(['no chunk contains react-pdf or pdfjs-dist'])
  })
})
