import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

// Source-scan guard for inline style strings. It checks that these
// assignments and calls take only static string literals (joined with `+` at
// most, no `${…}`, no `+=`):
//   - `….cssText = …` and `….style['cssText'] = …`
//   - `….style = …` (a whole style string assigned to an element)
//   - `….setAttribute('style', …)`
// It recognises these forms by their text and does not follow data flow.
//
// Data-dependent values, such as the colors users choose for tags, privacy
// zones and custom maps, are set as single style properties instead. That is
// safe only for properties that accept nothing but a color
// (`backgroundColor`, `color`, `borderTopColor`, …), with the value passed
// through `safeCssColor` (`@/lib/cssColor`); shorthand properties such as
// `background`, `border-image`, `list-style` or `content` also accept
// `url(…)` and must not receive such values. This guard does not check
// single property assignments.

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

/** Index just after the static string literal at `i`, or -1 when there is none (or it interpolates). */
function staticLiteralEnd(text: string, i: number): number {
  const q = text[i]
  if (q !== "'" && q !== '"' && q !== '`') return -1
  let j = i + 1
  while (j < text.length && text[j] !== q) {
    if (text[j] === '\\') j++
    else if (q === '`' && text[j] === '$' && text[j + 1] === '{') return -1
    else if (q !== '`' && text[j] === '\n') return -1
    j++
  }
  return j < text.length ? j + 1 : -1
}

function skipSpace(text: string, i: number): number {
  while (i < text.length && /\s/.test(text[i])) i++
  return i
}

/** True when the expression at `i` is one or more static literals joined with `+`, ending the expression. */
function isStaticStringExpr(text: string, i: number, terminators: string): boolean {
  let j = skipSpace(text, i)
  for (;;) {
    const end = staticLiteralEnd(text, j)
    if (end < 0) return false
    j = skipSpace(text, end)
    if (text[j] === '+' && text[j + 1] !== '=') {
      j = skipSpace(text, j + 1)
      continue
    }
    // A line break ends the statement (no semicolons in this code base).
    return j >= text.length || terminators.includes(text[j]) || text.slice(end, j).includes('\n')
  }
}

function lineOf(text: string, index: number): number {
  return text.slice(0, index).split('\n').length
}

/** Locations of inline style strings that are not static. */
function dynamicStyleStrings(text: string): number[] {
  const lines: number[] = []
  const assignments = [
    /\.cssText\s*(\+?=)(?!=)/g,
    /\.style\s*\[\s*(?:'cssText'|"cssText"|`cssText`)\s*\]\s*(\+?=)(?!=)/g,
    /\.style\s*(\+?=)(?!=)/g,
  ]
  for (const re of assignments) {
    for (const m of text.matchAll(re)) {
      const at = m.index + m[0].length
      if (m[1] === '+=' || !isStaticStringExpr(text, at, ';}),')) lines.push(lineOf(text, m.index))
    }
  }
  for (const m of text.matchAll(/\.setAttribute\(\s*(['"`])style\1\s*,/g)) {
    if (!isStaticStringExpr(text, m.index + m[0].length, ')')) lines.push(lineOf(text, m.index))
  }
  return lines
}

describe('inline style strings', () => {
  it('recognises static and dynamic style strings', () => {
    expect(dynamicStyleStrings("el.style.cssText = 'a:b;'\n")).toEqual([])
    expect(dynamicStyleStrings('el.style.cssText = `\n  a: b;\n`\n')).toEqual([])
    expect(dynamicStyleStrings('el.style.cssText =\n  \'a:b;\' +\n  "c:d"\n')).toEqual([])
    expect(dynamicStyleStrings("el.setAttribute('style', 'a:b')\n")).toEqual([])
    expect(dynamicStyleStrings('el.style.cssText = `background:${c};`\n')).toEqual([1])
    expect(dynamicStyleStrings("x\nel.style.cssText = 'a:' + c\n")).toEqual([2])
    expect(dynamicStyleStrings("el.style.cssText = ['a:b'].join(';')\n")).toEqual([1])
    expect(dynamicStyleStrings('el.style.cssText = css\n')).toEqual([1])
    expect(dynamicStyleStrings("el.style.cssText += 'a:b'\n")).toEqual([1])
    expect(dynamicStyleStrings('el.setAttribute("style", `color:${c}`)\n')).toEqual([1])
    expect(dynamicStyleStrings("el.style['cssText'] = 'a:b'\n")).toEqual([])
    expect(dynamicStyleStrings("el.style['cssText'] = 'a:' + c\n")).toEqual([1])
    expect(dynamicStyleStrings('el.style["cssText"] += `a:b`\n')).toEqual([1])
    expect(dynamicStyleStrings("el.style = 'a:b'\n")).toEqual([])
    expect(dynamicStyleStrings('el.style = `color:${c}`\n')).toEqual([1])
    expect(dynamicStyleStrings('if (el.style === s) x()\n')).toEqual([])
    expect(dynamicStyleStrings('el.style.backgroundColor = c\n')).toEqual([])
  })

  it('are static string literals across the source tree', () => {
    const offenders: string[] = []
    for (const file of sourceFiles(SRC)) {
      const text = readFileSync(file, 'utf8')
      for (const line of dynamicStyleStrings(text)) {
        offenders.push(`${relative(SRC, file).split(sep).join('/')}:${line}`)
      }
    }
    expect(offenders).toEqual([])
  })
})
