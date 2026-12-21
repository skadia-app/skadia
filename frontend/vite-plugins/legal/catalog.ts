import type { NoticeComponent as Component } from '../../src/lib/noticeComponent.ts'
import { createHash } from 'node:crypto'
import fs from 'node:fs'
import { readRegularFile } from '../../scripts/fetch-basemap-assets.mjs'
import path from 'node:path'
import { publicSource, validRelease } from '../../src/lib/publicSource.ts'

export const sha = (bytes: string | Buffer) => createHash('sha256').update(bytes).digest('hex')
export function requireEvidence(value: unknown, reason: string): asserts value {
  if (!value) throw new Error(reason)
}
export function localFile(root: string, relative: string) {
  const file = path.resolve(root, relative)
  requireEvidence(file.startsWith(path.resolve(root) + path.sep), relative)
  return readRegularFile(file)
}
export function read(root: string, relative: string, hash?: string) {
  const bytes = localFile(root, relative)
  requireEvidence(!hash || sha(bytes) === hash, relative)
  const value = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes)
  requireEvidence(value.trim() && !value.includes('\0'), relative)
  return value
}
// Reassemble upstream credit lines before checking the original text digest.
export function creditedText(legal: string, body: string, hash: string) {
  const value = body.replace(/\{\{credit:([a-z]+)\}\}/g, (_, key: string) => {
    const credits = JSON.parse(read(legal, 'AUTHORS'))
    requireEvidence(Object.hasOwn(credits, key) && typeof credits[key] === 'string', key)
    return credits[key]
  })
  requireEvidence(sha(value) === hash, 'notice text changed')
  return value
}
export type Text = { label: string; value: string; role?: string }
export type Entry = Omit<Component, 'id' | 'carriers' | 'texts'>
export class Catalog {
  private readonly items = new Map<string, Component>()
  private readonly texts = new Map<string, string>()

  add(entry: Entry, fingerprint: string, files: Text[], carrier?: string) {
    requireEvidence(files.length && files.some(t => !t.role || t.role === 'license'), entry.name)
    requireEvidence(!entry.source || publicSource(entry.source), entry.name)
    requireEvidence(
      entry.name &&
        entry.license &&
        fingerprint &&
        !/[\r\n\t]/.test([entry.name, entry.license, entry.version].join('')),
      entry.name,
    )
    const id = sha(JSON.stringify([entry.name, entry.version, entry.source, fingerprint]))
    const refs = files.map(({ value, label, role = 'license' }) => {
      requireEvidence(value.trim() && label, entry.name)
      const hash = sha(value)
      this.texts.set(hash, value)
      return { hash, label, role }
    })
    const previous = this.items.get(id)
    if (previous) {
      requireEvidence(
        previous.license === entry.license &&
          previous.kind === entry.kind &&
          JSON.stringify(previous.texts) === JSON.stringify(refs),
        entry.name,
      )
    } else this.items.set(id, { ...entry, id, carriers: [], texts: refs })
    const component = this.items.get(id)!
    if (carrier) {
      requireEvidence(this.items.get(carrier)?.kind === 'package' && carrier !== id, entry.name)
      if (!component.carriers.includes(carrier)) component.carriers.push(carrier)
    }
    return id
  }
  output() {
    const components = [...this.items.values()].sort((a, b) => {
      const key = (c: Component) => [c.name, c.version, c.id].join('\0')
      return key(a) < key(b) ? -1 : 1
    })
    requireEvidence(components.length, 'empty catalog')
    const lines: string[] = []
    for (const c of components) {
      c.carriers.sort()
      lines.push([c.name, c.version, c.license].filter(Boolean).join(' '))
      if (c.source) lines.push(c.source)
      for (const id of c.carriers) {
        const parent = this.items.get(id)!
        lines.push('Included in ' + parent.name + ' ' + parent.version)
      }
      for (const ref of c.texts) lines.push('', ref.label, this.texts.get(ref.hash)!)
      lines.push('')
    }
    const texts = Object.fromEntries([...this.texts].sort(([a], [b]) => (a < b ? -1 : 1)))
    return { json: JSON.stringify({ schemaVersion: 1, components, texts }) + '\n', text: lines.join('\n') }
  }
}

export function sourceMetadata(env: NodeJS.ProcessEnv) {
  const source = env.SKADIA_SOURCE_URL
  const release = env.SKADIA_RELEASE
  const commit = env.VITE_SKADIA_GIT_COMMIT
  if (source) requireEvidence(publicSource(source) && !/[<>"']/.test(source), 'invalid public source URL')
  if (release) requireEvidence(validRelease(source, commit, release), 'invalid release or missing source')
  return { 'source-url': source, release, commit: commit && /^[0-9a-f]{7,40}$/i.test(commit) ? commit : undefined }
}
export function publish(dir: string, output: ReturnType<Catalog['output']>, project: string, env: NodeJS.ProcessEnv) {
  const metadata: Record<string, string | undefined> = { ...sourceMetadata(env) }
  for (const [key, file, body] of [
    ['notices-json', 'third-party-notices.json', output.json],
    ['notices-text', 'third-party-notices.txt', output.text],
    ['license-text', 'skadia-license.txt', project],
  ]) {
    const target = 'assets/legal/' + sha(body) + '/' + file
    fs.mkdirSync(path.dirname(path.join(dir, target)), { recursive: true })
    for (const name of [file, target]) fs.writeFileSync(path.join(dir, name), body)
    metadata[key] = '/' + target
  }
  const tags = Object.entries(metadata)
    .filter(([, v]) => v)
    .map(([k, v]) => '<meta name="skadia-' + k + '" content="' + v?.replaceAll('&', '&amp;') + '">')
    .join('\n')
  const links =
    '<noscript><a href="' +
    metadata['license-text'] +
    '">GNU AGPL v3</a> · <a href="' +
    metadata['notices-text'] +
    '">Third-party notices</a></noscript>'
  const html = read(dir, 'index.html')
  requireEvidence(html.includes('</head>') && html.includes('</body>'), 'missing HTML anchors')
  fs.writeFileSync(
    path.join(dir, 'index.html'),
    html.replace('</head>', () => tags + '\n</head>').replace('</body>', links + '\n</body>'),
  )
}
