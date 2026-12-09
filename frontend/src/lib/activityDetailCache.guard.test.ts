import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

// Source-scan guard: the activity detail cache has one writer, and the value
// check is read only through its own queries. Edit responses replace the
// cached detail with bodies that carry no value check, so a component reading
// it from the detail would show stale or missing state.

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

const DETAIL_WRITE = /setQuer(?:y|ies)Data\s*(?:<[^>]*>)?\s*\(\s*(?:\{\s*queryKey\s*:\s*)?\[\s*['"`]activity['"`]\s*,/

const VALUE_CHECK_READERS = new Set(['api/valueCheck.ts', 'hooks/useActivityValueCheck.ts'])

// The background job type `value_check` shares the name; these lines name the
// job type only and never touch the field.
const JOB_TYPE_LINES: Record<string, RegExp> = {
  'api/jobs.ts': /^\s*\|\s*'value_check'\s*$/,
  'lib/jobLabels.ts': /^\s*value_check:\s*'valueCheck',\s*$/,
  'lib/reprocessScopes.ts': /^export const VALUE_CHECK_SCOPE = 'value_check'$/,
}

describe('activity detail cache guard', () => {
  it('finds the source tree', () => {
    expect(files.some(f => f.rel === 'lib/activityDetailCache.ts')).toBe(true)
    expect(files.length).toBeGreaterThan(100)
  })

  it('writes the activity detail cache only through setActivityDetail', () => {
    const offenders = files
      .filter(f => f.rel !== 'lib/activityDetailCache.ts' && DETAIL_WRITE.test(f.text))
      .map(f => f.rel)
    expect(offenders).toEqual([])
  })

  it('reads value_check only in the value-check modules', () => {
    const offenders: string[] = []
    for (const f of files) {
      if (VALUE_CHECK_READERS.has(f.rel) || /^lib\/valueCheck[^/]*\.ts$/.test(f.rel)) continue
      const allowed = JOB_TYPE_LINES[f.rel]
      f.text.split('\n').forEach((line, i) => {
        if (!/\bvalue_check\b/.test(line)) return
        if (allowed?.test(line)) return
        offenders.push(`${f.rel}:${i + 1}`)
      })
    }
    expect(offenders).toEqual([])
  })

  it('detects a direct detail write', () => {
    expect(DETAIL_WRITE.test("qc.setQueryData(['activity', id], updated)")).toBe(true)
    expect(DETAIL_WRITE.test('qc.setQueryData<Activity>(\n  ["activity", id],\n  updated)')).toBe(true)
    expect(DETAIL_WRITE.test("qc.setQueryData(['activity-streams', id], s)")).toBe(false)
    expect(DETAIL_WRITE.test("qc.setQueryData(['activities'], s)")).toBe(false)
  })
})
