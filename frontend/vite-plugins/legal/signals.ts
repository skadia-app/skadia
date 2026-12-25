import fs from 'node:fs'
import path from 'node:path'
import { read, requireEvidence, sha } from './catalog.ts'

export function signals(source: string) {
  const marker =
    /\blicen[sc]e\b|©|\(c\)\s+\w|@preserve\b|SPDX-License-Identifier:|copyright\s+(?:\S+)|permission is hereby granted|licensed under|(?:adapted|copied|code|derived) from\b/i
  const found: string[] = []
  for (const m of source.matchAll(/\/\*[\s\S]*?\*\/|(?:[;{}]|(?<!:))\/\/[^\n]*/gm)) {
    if (marker.test(m[0])) found.push(m[0].trim())
  }
  return found
}

export type SourceMapInput = { sources: string[]; sourcesContent?: (string | null)[] }
export function sourceMap(root: string, entry: string, source: string): SourceMapInput | undefined {
  const refs = [...source.matchAll(/(?:\/\/|\/\*)[#@]\s*sourceMappingURL=([^\s*]+)/g)]
  const ref = refs.at(-1)?.[1]
  if (ref?.startsWith('data:')) {
    requireEvidence(/^data:application\/json(?:;charset=[\w-]+)?;base64,/i.test(ref), entry)
    return JSON.parse(Buffer.from(ref.split(',')[1], 'base64').toString('utf8'))
  }
  if (ref) requireEvidence(!ref.includes(':') && !ref.startsWith('/') && !ref.includes('\\'), entry)
  const name = ref ? path.join(path.dirname(entry), ref) : entry + '.map'
  if (!ref && !fs.existsSync(path.join(root, name))) return
  return JSON.parse(read(root, name))
}

export class Review {
  private details: { carrier: string; entry: string; file: string; fingerprint: string }[] = []
  private blocks = new Map<string, Set<string>>()
  // Only the notices themselves count. Many packages repeat their own version
  // in them or put a build hash into file names, so both change with every
  // release while the terms stay the same.
  inspect(name: string, version: string, entry: string, source: string, map?: SourceMapInput) {
    const add = (file: string, content: string) => {
      for (const match of signals(content)) {
        const rows = this.blocks.get(name) ?? new Set<string>()
        const fingerprint = sha(match.replaceAll('v' + version, 'v<version>'))
        if (diagnose()) this.details.push({ carrier: name, entry, file, fingerprint })
        rows.add(fingerprint)
        this.blocks.set(name, rows)
      }
    }
    add(entry, source)
    map?.sourcesContent?.forEach((value, i) => {
      if (value) add(map.sources[i], value)
    })
  }
  check(root: string, packages: string[], evidence?: unknown) {
    const markers = Object.fromEntries(
      [...this.blocks].sort(([a], [b]) => (a < b ? -1 : 1)).map(([name, rows]) => [name, sha([...rows].sort().join())]),
    )
    const approved = JSON.parse(read(root, 'legal/markers.json'))
    const changed = [...new Set([...Object.keys(markers), ...Object.keys(approved)])].filter(
      k => markers[k] !== approved[k],
    )
    const expected: string[] = JSON.parse(read(root, 'legal/contributions.json'))
    const added = packages.filter(k => !expected.includes(k))
    const removed = expected.filter(k => !packages.includes(k))
    if (diagnose()) {
      const dir = path.join(root, 'node_modules/.cache/skadia-legal')
      fs.mkdirSync(dir, { recursive: true })
      fs.writeFileSync(
        path.join(dir, 'review.json'),
        JSON.stringify({ packages, added, removed, changed, markers, details: this.details, evidence }, null, 2),
      )
    }
    requireEvidence(
      !added.length && !removed.length && !changed.length,
      'Review required: ' + [...added, ...removed, ...changed].join(', '),
    )
  }
}
export function diagnose() {
  return process.env.SKADIA_LEGAL_DIAGNOSTICS === '1' && !process.env.CI
}
