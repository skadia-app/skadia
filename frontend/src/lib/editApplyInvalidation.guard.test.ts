import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

// Source-scan guard: applying the editor draft records its trim and
// discarding edits removes the trims, so both change the activity's window,
// the value check's file values and the effective totals. Every module that
// calls one of these endpoints refreshes the reads with invalidateAfterEditApply.

const SRC = join(__dirname, '..')

function sourceFiles(dir: string): string[] {
  const out: string[] = []
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) {
      out.push(...sourceFiles(path))
    } else if (/\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name) && !name.endsWith('.d.ts')) {
      out.push(path)
    }
  }
  return out
}

const files = sourceFiles(SRC).map(path => ({
  rel: relative(SRC, path).split(sep).join('/'),
  text: readFileSync(path, 'utf8'),
}))

// POST /activities/{id}/edits/apply and DELETE /activities/{id}/edits.
const APPLY = /\/edits\/apply`/
const DISCARD = /\/edits`\s*,\s*\{\s*method:\s*'DELETE'/

describe('edit apply invalidation guard', () => {
  it('finds the endpoint calls', () => {
    expect(files.filter(f => APPLY.test(f.text)).map(f => f.rel)).toEqual(['pages/ActivityEditorPage.tsx'])
    expect(files.filter(f => DISCARD.test(f.text)).map(f => f.rel)).toEqual(['pages/ActivityEditorPage.tsx'])
  })

  it('refreshes the value check and the totals readers after applying or discarding edits', () => {
    const offenders = files
      .filter(f => APPLY.test(f.text) || DISCARD.test(f.text))
      .filter(f => !/\binvalidateAfterEditApply\(/.test(f.text))
      .map(f => f.rel)
    expect(offenders).toEqual([])
  })
})
