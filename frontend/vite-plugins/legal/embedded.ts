import type { SourceMapInput } from './signals.ts'
import { type Catalog, creditedText, read, sha, requireEvidence } from './catalog.ts'

type Rule = {
  carrier: string
  integrity: string
  entry: string
  part: string
  version: string | null
  license: string
  source: string
  reason: string
  sources: { path: string; sha256: string }[]
  texts: string[]
}
export function mappedSources(map: SourceMapInput, self?: string) {
  const parts = new Map<string, Map<string, string>>()
  map.sources.forEach((source, index) => {
    const match = source.replaceAll('\\', '/').match(/(?:^|\/)node_modules\/((?:@[^/]+\/)?[^/]+)\/(?!.*node_modules\/)/)
    if (!match || match[1] === self) return
    const content = map.sourcesContent?.[index]
    requireEvidence(content, source)
    const hashes = parts.get(match[1]) ?? new Map<string, string>()
    requireEvidence(!hashes.has(source), source)
    hashes.set(source, sha(content))
    parts.set(match[1], hashes)
  })
  return parts
}
export function coreVersion(sources: string[]) {
  const versions = sources.map(src => {
    const set = new Set([...src.matchAll(/core-js\/blob\/v(\d+\.\d+\.\d+)\/LICENSE/g)].map(m => m[1]))
    requireEvidence(set.size === 1, 'ambiguous polyfills')
    return [...set][0]
  })
  requireEvidence(versions.length && new Set(versions).size === 1, 'inconsistent polyfills')
  return versions[0]
}
function fingerprint(rule: Rule) {
  return sha([...new Set(rule.sources.map(s => s.sha256))].sort().join())
}
export class Embedded {
  private rules: Rule[]
  private texts: Record<string, string>
  private used = new Set<Rule>()
  evidence() {
    return Array.from(this.used, rule => ({
      ...rule,
      evidence: 'source map',
      fingerprint: fingerprint(rule),
      certainty: rule.version ? 'version matched' : 'version unresolved',
    }))
  }
  private usedTexts = new Set<string>()
  constructor(dir: string) {
    this.rules = JSON.parse(
      read(dir, 'embedded/rules.json', '4c0a560ce68f09ba22d69e741e714aaed138a6002d54957c38609c860bac5ea2'),
    )
    const texts: Record<string, string> = JSON.parse(read(dir, 'embedded/texts.json'))
    this.texts = Object.fromEntries(
      Object.entries(texts).map(([hash, value]) => [hash, creditedText(dir, value, hash)]),
    )
  }
  inspect(catalog: Catalog, id: string, map: SourceMapInput, carrier: string, integrity: string, entry: string) {
    const parts = mappedSources(map, carrier.slice(0, carrier.lastIndexOf('@')))
    for (const [part, found] of parts) {
      const matching = this.rules.filter(rule => rule.carrier === carrier && rule.entry === entry && rule.part === part)
      requireEvidence(matching.length, carrier + ' ' + entry + ' ' + part)
      for (const rule of matching) {
        requireEvidence(rule.integrity === integrity && rule.reason && rule.sources.length && rule.source, part)
        for (const { path: file, sha256: h } of rule.sources)
          requireEvidence(found.get(file) === h && found.delete(file), part + ' changed')
        const files = rule.texts.map((hash, i) => {
          const value = this.texts[hash]
          requireEvidence(value, part)
          this.usedTexts.add(hash)
          const notice = part.startsWith('@fluent/') && i === 1
          return { label: notice ? 'NOTICE' : 'LICENSE', role: notice ? 'notice' : 'license', value }
        })
        catalog.add(
          { name: part, version: rule.version, license: rule.license, kind: 'embedded', source: rule.source },
          fingerprint(rule),
          files,
          id,
        )
        this.used.add(rule)
      }
      requireEvidence(!found.size, part + ' new source')
    }
  }
  finish(version: string) {
    requireEvidence(
      this.rules.some(r => r.part === 'core-js' && r.version === version) &&
        this.rules.every(r => this.used.has(r) && (r.part !== 'core-js' || r.version === version)),
      'unused or outdated embedded rule',
    )
    requireEvidence(Object.keys(this.texts).length === this.usedTexts.size, 'unused embedded text')
  }
}
