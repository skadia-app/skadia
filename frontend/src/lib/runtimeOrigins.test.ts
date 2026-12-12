import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'

// The Content Security Policy only allows scripts, workers and fonts from the
// own origin. Code that points the browser at another origin for them breaks
// at runtime with only a console message, so these guards pin it in source.

const SRC_DIR = path.resolve(process.cwd(), 'src')

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap(entry => {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) return entry.name === 'test' || entry.name === '__tests__' ? [] : sourceFiles(full)
    return /\.(ts|tsx)$/.test(entry.name) && !/\.test\.(ts|tsx)$/.test(entry.name) ? [full] : []
  })
}

const files = sourceFiles(SRC_DIR).map(file => ({
  file: path.relative(SRC_DIR, file),
  text: readFileSync(file, 'utf8'),
}))

describe('runtime resources stay on the own origin', () => {
  it('scans the application source', () => {
    expect(files.length).toBeGreaterThan(100)
  })

  it('has no protocol-relative URL literals', () => {
    const offenders = files.flatMap(({ file, text }) =>
      [...text.matchAll(/['"`]\/\/[\w.-]+\.[a-z]{2,}[/:'"`$]/gi)].map(m => `${file}: ${m[0]}`),
    )
    expect(offenders).toEqual([])
  })

  it('points the document viewer worker only at the shipped copy', () => {
    const assignments = files.flatMap(({ file, text }) =>
      [...text.matchAll(/workerSrc\s*=\s*([^\n;]+)/g)].map(m => ({ file, value: m[1].trim() })),
    )
    expect(assignments.length).toBeGreaterThan(0)
    for (const { file, value } of assignments) {
      expect(`${file}: ${value}`).toMatch(/: pdfjsWorkerSrc\(/)
    }
  })

  it('loads no script or worker from an absolute URL', () => {
    const offenders = files.flatMap(({ file, text }) =>
      [...text.matchAll(/\b(?:import|importScripts|new (?:Shared)?Worker)\(\s*['"`](?:https?:)?\/\/[^'"`]*/g)].map(
        m => `${file}: ${m[0]}`,
      ),
    )
    expect(offenders).toEqual([])
  })
})
