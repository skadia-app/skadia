import { Review, sourceMap } from './signals.ts'
import fs from 'node:fs'
import path from 'node:path'
import { type Catalog, creditedText, type Entry, type Text, read, requireEvidence, sha } from './catalog.ts'
import { Embedded } from './embedded.ts'

interface Supplement {
  files: Record<string, string>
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

// Everything reviewed for a package except its version: license identifier,
// its own license and notice files, and the file that contains foreign code.
export function checkReviewed(
  name: string,
  rule: Pick<Supplement, 'license' | 'reason' | 'files' | 'hash'>,
  found: { license: string; files: Text[]; entry: string },
) {
  requireEvidence(rule.license === found.license && rule.reason, name)
  requireEvidence(
    found.files.length === Object.keys(rule.files).length &&
      found.files.every(({ label, value }) => rule.files[label] === sha(value)),
    name + ' license text changed',
  )
  requireEvidence(sha(found.entry) === rule.hash, name + ' entry changed')
}

export function addPackages(catalog: Catalog, root: string, inputs: Set<string>, version: string) {
  const legal = path.join(root, 'legal')
  const lock = JSON.parse(read(root, 'package-lock.json')).packages
  const supplements: Record<string, Supplement> = JSON.parse(
    read(legal, 'supplements.json', 'd89786a5290183705724e5cd1143157b6f8c8ee5ad760bfc370d601b70aa5c90'),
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
      requireEvidence(roots.get(key)?.has(rule.entry), name + ' entry changed')
      checkReviewed(name, rule, { license, files, entry: read(pkg, rule.entry) })
      applied.add(name)
    }
    if (name === '@protomaps/basemaps') {
      requireEvidence(rule && !files.length, name)
      files.push({
        label: 'LICENSE.md',
        value: read(legal, 'basemaps.txt', '74f975cfedd168098c43b5cfd6e587e40604684c4ffcec3e90d24b3b09c061b0'),
      })
    }
    // The distributed parser omits the license from the matching upstream tag.
    if (name === 'saxes') {
      requireEvidence(pkgVersion === '6.0.0' && roots.get(key)?.has('saxes.js'), name)
      checkReviewed(
        name,
        {
          license: 'ISC',
          files: {},
          reason: 'License at v6.0.0, including the original parser notice.',
          hash: 'd00e2ba27ed7d6ac961d03ff14d6b8c0eb5bf063ed2c996c22c6df06ac121423',
        },
        { license, files, entry: read(pkg, 'saxes.js') },
      )
      files.push({
        label: 'LICENSE',
        value: read(legal, 'saxes.txt', '0fac2374380621b22e6b50451057721a9c52935b02d16d106a9f04897f061d0e'),
      })
    }
    const id = catalog.add({ name, version: pkgVersion, license, kind: 'package' }, pin.integrity, files)
    for (const part of rule?.parts ?? []) {
      const texts = Object.entries(part.texts).map(([label, hash]) => ({
        label: path.basename(label),
        value: creditedText(legal, read(root, label), hash),
      }))
      const fingerprint = sha(JSON.stringify([pin.integrity, rule?.entry, part.texts]))
      // Links into the package's own repository name the installed version.
      const source = part.source?.replaceAll('{version}', pkgVersion)
      catalog.add(
        { name: part.name, version: null, kind: part.kind, license: part.license, source },
        fingerprint,
        texts,
        id,
      )
    }
    for (const entry of roots.get(key)!) {
      if (!isSourceEntry(entry)) continue
      const source = read(pkg, entry)
      const map = sourceMap(pkg, entry, source)
      review.inspect(key, pkgVersion, entry, source, map)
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
