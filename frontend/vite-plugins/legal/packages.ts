import { Review, sourceMap } from './signals.ts'
import fs from 'node:fs'
import path from 'node:path'
import { type Catalog, creditedText, type Entry, type Text, read, requireEvidence, sha } from './catalog.ts'
import { Embedded } from './embedded.ts'

interface Supplement {
  version: string
  integrity: string
  entry: string
  hash: string
  license: string
  reason: string
  parts: { name: string; license: string; kind: Entry['kind']; source: string | null; texts: Record<string, string> }[]
}

export function packagePath(id: string) {
  const key = id.split(/[?#]/)[0].replaceAll('\\', '/')
  const match = key.match(/^(.*\/)?node_modules\/((?:@[^/]+\/)?[^/]+)\/(.+)$/)
  if (!match) return
  return { root: (match[1] ?? '') + 'node_modules/' + match[2], entry: match[3] }
}

export function packageTexts(root: string, license: string): Text[] {
  const files: string[] = []
  const visit = (dir: string) => {
    for (const item of fs.readdirSync(path.join(root, dir), { withFileTypes: true })) {
      if (item.name === 'node_modules') continue
      const relative = path.posix.join(dir, item.name)
      if (item.isDirectory()) visit(relative)
      else if (
        /^(?:licen[cs]e|copying|notice|copyright|third[-_]party|authors|patents)(?:[._-]|notice|$)/i.test(item.name) ||
        /(?:^|\/)licenses?\//i.test(relative)
      ) {
        if (!/\.(?:[mc]?js|map|ts|css)$/i.test(item.name)) files.push(relative)
      }
    }
  }
  visit('')
  const reference = /^SEE LICENSE IN (.+)$/i.exec(license)?.[1]
  if (reference && !files.includes(reference)) files.push(reference)
  return files.sort().map(label => ({
    label,
    value: read(root, label),
    role: /^(?:licen[cs]e|copying)(?:[._-]|$)/i.test(label) || label === reference ? 'license' : 'notice',
  }))
}

export function addPackages(catalog: Catalog, root: string, inputs: Set<string>, version: string) {
  const legal = path.join(root, 'legal')
  const lock = JSON.parse(read(root, 'package-lock.json')).packages
  const supplements: Record<string, Supplement> = JSON.parse(
    read(legal, 'supplements.json', '188bed0d66f20a2559cf523a2e9b0fde7fff5d2c1b5df525d049e3866aad5df2'),
  )
  const embedded = new Embedded(legal)
  const roots = new Map<string, Set<string>>()
  for (const input of inputs) {
    const info = packagePath(input)
    if (!info) {
      const file = path.relative(root, path.resolve(root, input.split(/[?#]/)[0]))
      requireEvidence(file === 'index.html' || file.startsWith('src' + path.sep), input)
      continue
    }
    const key = path.relative(root, path.resolve(root, info.root)).replaceAll('\\', '/')
    requireEvidence(key.startsWith('node_modules/'), input)
    const entries = roots.get(key) ?? new Set<string>()
    entries.add(info.entry)
    roots.set(key, entries)
  }
  const review = new Review()
  const applied = new Set<string>()
  for (const key of [...roots.keys()].sort()) {
    const pkg = path.join(root, key)
    const { name, version: pkgVersion, license } = JSON.parse(read(root, key + '/package.json'))
    const pin = lock[key]
    requireEvidence(
      pin?.integrity &&
        pin.version === pkgVersion &&
        typeof license === 'string' &&
        (!pin.license || pin.license === license),
      key,
    )
    const files = packageTexts(pkg, license)
    const rule = supplements[name]
    if (rule) {
      requireEvidence(
        rule.integrity === pin.integrity && rule.license === license && rule.version === pkgVersion && rule.reason,
        name,
      )
      requireEvidence(
        roots.get(key)?.has(rule.entry) && sha(read(pkg, rule.entry)) === rule.hash,
        name + ' entry changed',
      )
      applied.add(name)
    }
    if (name === '@protomaps/basemaps') {
      requireEvidence(rule && !files.length, name)
      files.push({
        label: 'LICENSE.md',
        value: read(legal, 'basemaps.txt', '74f975cfedd168098c43b5cfd6e587e40604684c4ffcec3e90d24b3b09c061b0'),
      })
    }
    const id = catalog.add({ name, version: pkgVersion, license, kind: 'package' }, pin.integrity, files)
    for (const part of rule?.parts ?? []) {
      const texts = Object.entries(part.texts).map(([label, hash]) => ({
        label: path.basename(label),
        value: creditedText(legal, read(root, label), hash),
      }))
      const fingerprint = sha(JSON.stringify([rule?.integrity, rule?.entry, part.texts]))
      catalog.add(
        { name: part.name, version: null, kind: part.kind, license: part.license, source: part.source ?? undefined },
        fingerprint,
        texts,
        id,
      )
    }
    for (const entry of roots.get(key)!) {
      if (!isSourceEntry(entry)) continue
      const source = read(pkg, entry)
      const map = sourceMap(pkg, entry, source)
      review.inspect(name, entry, source, map)
      if (map) embedded.inspect(catalog, id, map, name + '@' + pkgVersion, pin.integrity, entry)
    }
  }
  embedded.finish(version)
  requireEvidence(applied.size === Object.keys(supplements).length, 'unused supplement')
  review.check(root, [...roots.keys()].sort(), { mapped: embedded.evidence(), supplements })
}

export function isSourceEntry(entry: string) {
  return /\.(?:[cm]?[jt]sx?|css|svg)$/.test(entry)
}
