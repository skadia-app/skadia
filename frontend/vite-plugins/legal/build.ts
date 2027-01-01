import fs from 'node:fs'
import path from 'node:path'
import type { Plugin, Rolldown } from 'vite'
import { basemapFiles } from '../../scripts/fetch-basemap-assets.mjs'
import { PDFJS_ASSETS_DIR } from '../../src/lib/pdfjsAssets.ts'
import { listPdfjsAssets, pdfjsLegacyWorker, resolvePdfjsDist } from '../pdfjsAssets.ts'
import { Catalog, localFile, publish, read, requireEvidence, sha } from './catalog.ts'
import { addPackages } from './packages.ts'
import { coreVersion } from './embedded.ts'
import { diagnose } from './signals.ts'

function checkPdf(root: string, dir: string, inputs: Set<string>, outputs: Set<string>) {
  const pdf = resolvePdfjsDist(root)
  const hashes: Record<string, string> = JSON.parse(read(root, 'legal/pdf-assets.json'))
  const assets = listPdfjsAssets(pdf.dir)
  const emitted = new Set([...outputs].filter(name => name.startsWith(PDFJS_ASSETS_DIR + '/')))
  requireEvidence(assets.length === Object.keys(hashes).length, 'PDF asset set')
  for (const { source, target } of assets) {
    const output = path.posix.join(PDFJS_ASSETS_DIR, pdf.version, target)
    const hash = hashes[target]
    requireEvidence(
      emitted.delete(output) &&
        hash &&
        sha(localFile(dir, output)) === hash &&
        sha(localFile(pdf.dir, path.relative(pdf.dir, source))) === hash,
      output,
    )
    inputs.add(source)
  }
  requireEvidence(!emitted.size, 'unknown PDF asset')
  // The minified worker has no adjacent map. Its reviewed byte hash above
  // binds it to the unminified build and companion map from the same package.
  inputs.add(path.join(pdf.dir, 'legacy/build/pdf.worker.mjs'))
  return coreVersion(
    [
      pdfjsLegacyWorker(pdf.dir),
      path.join(pdf.dir, 'legacy/build/pdf.mjs'),
      path.join(pdf.dir, 'legacy/web/pdf_viewer.mjs'),
    ].map(file => read(pdf.dir, path.relative(pdf.dir, file))),
  )
}

// Fingerprint the emitted data URLs. These include artwork supplied by
// the map and PDF style sheets with no separate emitted files.
export function cssImages(css: string) {
  return [...css.matchAll(/url\(\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^)]*)\s*\)/gi)]
    .map(m => m[1].replace(/^['"]|['"]$/g, ''))
    .filter(url => /^data:/i.test(url))
    .map(url => sha(url))
}

function checkPublic(catalog: Catalog, root: string, dir: string, outputs: Set<string>) {
  const images = [...outputs]
    .filter(f => f.endsWith('.css'))
    .flatMap(f => cssImages(read(dir, f)))
    .sort()
  requireEvidence(sha(images.join()) === read(root, 'legal/css-images.sha256').trim(), 'embedded artwork changed')
  const manifest = JSON.parse(read(root, 'basemap-assets.manifest.json'))
  const files: Record<string, string> = JSON.parse(read(root, 'legal/public.json'))
  const prefix = 'basemap-assets/' + manifest.version + '/'
  for (const [name, hash] of Object.entries(basemapFiles(manifest))) files[prefix + name] = hash
  for (const [name, hash] of Object.entries(files)) {
    requireEvidence(sha(localFile(dir, name)) === hash, name)
    outputs.add(name)
  }
  for (const [name, kind, license, label] of [
    ['Noto Sans', 'font', 'OFL-1.1', 'fonts/OFL.txt'],
    ['Map sprites', 'icon', 'MIT', 'sprites/' + manifest.spriteVersion + '/LICENSE.txt'],
  ] as const) {
    catalog.add({ name, kind, license, version: manifest.version }, files[prefix + label], [
      { label, value: read(dir, prefix + label) },
    ])
  }
  for (const entry of fs.readdirSync(dir, { recursive: true, withFileTypes: true })) {
    if (entry.isDirectory()) continue
    const file = path.relative(dir, path.join(entry.parentPath, entry.name)).replaceAll('\\', '/')
    requireEvidence(entry.isFile() && outputs.delete(file), file)
  }
  requireEvidence(!outputs.size, [...outputs].join(','))
}

function mask(error: unknown): never {
  if (diagnose()) throw error
  throw new Error(
    'Web license validation failed (1 error). Reproduce locally with SKADIA_LEGAL_DIAGNOSTICS=1 npm run build.',
  )
}
function collect(
  root: string,
  bundle: Rolldown.OutputBundle,
  inputs: Set<string>,
  outputs: Set<string>,
  workers: ReadonlySet<string> = new Set(),
) {
  const styles = new Set(
    Object.values(bundle).flatMap(o => (o.type === 'chunk' ? [...(o.viteMetadata?.importedCss ?? [])] : [])),
  )
  for (const output of Object.values(bundle)) {
    outputs.add(output.fileName)
    if (output.type === 'chunk') {
      for (const [id, module] of Object.entries(output.modules)) {
        if (!module.renderedLength && !id.endsWith('.css')) continue
        if (id.startsWith('\0')) {
          requireEvidence(/^\0(?:vite\/(?:modulepreload-polyfill|preload-helper)|rolldown\/runtime)\.js$/.test(id), id)
          inputs.add('node_modules/' + id.slice(1).split('/')[0] + '/package.json')
        } else inputs.add(id)
      }
    } else {
      const file = output.fileName
      if (file.startsWith(PDFJS_ASSETS_DIR + '/') || file === 'index.html') continue
      if (file.endsWith('.css')) {
        requireEvidence(styles.has(file), file)
        for (const origin of output.originalFileNames) inputs.add(origin)
        continue
      }
      if (workers.has(file)) continue
      requireEvidence(output.originalFileNames.length, file)
      for (const name of output.originalFileNames) {
        requireEvidence(
          /^(?:node_modules\/country-flag-icons\/3x2\/[\w-]+\.svg|node_modules\/@fontsource-variable\/inter\/files\/[\w-]+\.woff2|src\/i18n\/locales\/[a-z]+\.json|src\/lib\/dictation\/recorder\.worklet\.js)$/.test(
            name,
          ) &&
            path.extname(name) === path.extname(file) &&
            localFile(root, name).equals(Buffer.from(output.source)),
          file,
        )
        inputs.add(name)
      }
    }
  }
}

export function legalBuild(root: string) {
  const inputs = new Set<string>()
  const outputs = new Set<string>()
  const workers = new Set<string>()
  const worker = (): Plugin => ({
    name: 'skadia-worker-notices',
    apply: 'build',
    generateBundle(_, bundle) {
      try {
        collect(root, bundle, inputs, workers)
      } catch (error) {
        mask(error)
      }
    },
  })
  const main: Plugin = {
    name: 'skadia-web-notices',
    apply: 'build',
    enforce: 'post',
    buildStart() {
      inputs.clear()
      outputs.clear()
      workers.clear()
    },
    writeBundle(options, bundle) {
      try {
        const dir = path.resolve(root, options.dir ?? 'dist')
        collect(root, bundle, inputs, outputs, workers)
        requireEvidence(workers.size && [...workers].every(file => outputs.has(file)), 'worker output mismatch')
        const catalog = new Catalog()
        const version = checkPdf(root, dir, inputs, outputs)
        checkPublic(catalog, root, dir, outputs)
        const css = 'src/index.css'
        if (inputs.has(path.join(root, css))) {
          const source = read(root, css)
          for (const tool of ['tailwindcss', '@tailwindcss/typography'])
            if (source.includes('@import "' + tool + '"') || source.includes('@plugin "' + tool + '"'))
              inputs.add('node_modules/' + tool + '/package.json')
        }
        addPackages(catalog, root, inputs, version)
        publish(dir, catalog.output(), read(root, 'legal/skadia.txt'), process.env)
      } catch (error) {
        mask(error)
      }
    },
  }
  return { main, worker }
}
