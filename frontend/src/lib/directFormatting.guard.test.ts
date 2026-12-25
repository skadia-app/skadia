import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

// Source-scan guard for dates, times and numbers formatted past the shared
// helpers. `fmtNumber`, `fmtDate`, their named variants and `numberFormat` /
// `dateFormat` (`@/lib/format`) follow the language of the app and take the
// time zone of the activity. A direct call easily falls back to the language
// and the time zone of the browser.
//
// It also finds clock times put together from `getHours()` and
// `getMinutes()`, which are always in the zone of the browser.
//
// The guard recognises direct calls by their text and skips comments. It does not see
// `toFixed`, which is also right for coordinates, keys, styles and
// calculations; text for users needs `fmtNumber(value, digits)` instead.

const SRC = join(__dirname, '..')

/** Files that may call the platform formatters, with the number of their calls. */
const ALLOWED: Record<string, number> = {
  // The shared helpers themselves, and the value of a date and time field.
  'lib/format.ts': 4,
  'lib/numberFormat.ts': 1,
  // Names of time zones and clock times for calculations, never shown.
  'lib/taskSchedule.ts': 4,
  // Sortable readings of a day and an instant, never shown.
  'components/gear/workshop/dates.ts': 2,
  // The value of a time field.
  'pages/ManualActivityPage.tsx': 2,
}

const DIRECT_CALL =
  /\.toLocale(?:Date|Time)?String\s*(?:\?\.\s*)?\(|\bIntl\s*\.\s*(?:NumberFormat|DateTimeFormat)\s*\(|\.get(?:Hours|Minutes)\s*\(/g

/** Comments start a line or follow a space or a brace, unlike `//` in an address. */
const COMMENT = /(^|[\s{(])(?:\/\*[\s\S]*?\*\/|\/\/.*)/gm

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

function directCalls(text: string): number {
  return [...text.replace(COMMENT, '$1').matchAll(DIRECT_CALL)].length
}

describe('direct formatting calls', () => {
  it('recognises direct calls', () => {
    expect(directCalls('n.toLocaleString()')).toBe(1)
    expect(directCalls("d?.toLocaleDateString('de')\nd.toLocaleTimeString()")).toBe(2)
    expect(directCalls('new Intl.NumberFormat(locale).format(n)')).toBe(1)
    expect(directCalls('new Intl.DateTimeFormat(locale, options)')).toBe(1)
    expect(directCalls('n.toLocaleString?.()')).toBe(1)
    expect(directCalls('`${d.getHours()}:${d.getMinutes()}`')).toBe(2)
    expect(directCalls('const f: Intl.NumberFormat = numberFormat(1)')).toBe(0)
    expect(directCalls('new Intl.ListFormat(locale)')).toBe(0)
    expect(directCalls('// n.toLocaleString()\n/* d.getHours() */\n/**\n * d.getMinutes()\n */')).toBe(0)
    expect(directCalls("open('https://example.org'); n.toLocaleString()")).toBe(1)
  })

  it('only appear in the shared helpers and in machine formats', () => {
    const found: Record<string, number> = {}
    for (const file of sourceFiles(SRC)) {
      const count = directCalls(readFileSync(file, 'utf8'))
      if (count > 0) found[relative(SRC, file).split(sep).join('/')] = count
    }
    expect(found).toEqual(ALLOWED)
  })
})
