import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

// Source-scan guard for strings that the browser parses as HTML: map popup
// bodies (`.setHTML(…)`) and chart tooltip formatters, which return HTML.
//
// Rules:
//   1. In every template literal that contains markup (`<tag`), and in
//      templates nested in its `${…}`, an interpolation that renders a name,
//      title, label, unit, text, description, note, tag, a chart's
//      `seriesName`/`axisValueLabel` or a map feature's `props`/`properties`
//      goes through `escapeHtml` (`@/lib/html`). Identifiers used only as a
//      test (`x ? …`, `x && …`, comparisons, `!x`) and object keys are not
//      rendered and do not count. The same applies to operands concatenated
//      with a markup string literal, and to what a chart `tooltip.formatter`
//      or a `…Html`/`…HTML`/`…Tooltip` function returns, markup or not:
//      returned templates and `+` concatenations, arrays joined into the
//      result (`lines.push(…)`, `const lines = rows.map(…)`), and text
//      appended with `html += …`.
//   2. `.setHTML(…)` takes a template literal or a call to a `…Html`/`…HTML`
//      builder, so the markup stays visible to rule 1.
//   3. `innerHTML` is only assigned static string literals.
//   4. No `dangerouslySetInnerHTML`, `outerHTML` assignment,
//      `insertAdjacentHTML`, `document.write`, `createContextualFragment`,
//      `srcdoc` or `parseFromString`, except for reading XML.
//
// Values are escaped where they are interpolated into the markup, not
// earlier, so the scan can see it. String tooltip templates (`'{b}: {d}%'`)
// are escaped by the chart library. Axis and series labels are drawn on the
// canvas and must not be escaped.
//
// Limits: the scan recognises text by its name and does not follow data
// flow. It does not see a value under another name (`const n = seg.name`,
// `const { name: n } = seg`), nor data handed to a translation under a
// neutral parameter name (`t('key', { v: seg.name })` is seen,
// `t('key', { v: n })` is not; `t()` does not escape its values). Such
// values are escaped where they enter the markup all the same.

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

// ── Lexing helpers ──────────────────────────────────────────────────────────

const REGEX_PRECEDERS = new Set([
  '(',
  ',',
  '=',
  ':',
  '[',
  '!',
  '&',
  '|',
  '?',
  '{',
  '}',
  ';',
  '+',
  '-',
  '*',
  '%',
  '<',
  '>',
  '~',
  '^',
])

/** True when a `/` at `i` starts a regular-expression literal rather than a division. */
function startsRegex(text: string, i: number): boolean {
  let j = i - 1
  while (j >= 0 && /\s/.test(text[j])) j--
  if (j < 0) return true
  if (REGEX_PRECEDERS.has(text[j])) return true
  return /\b(?:return|typeof|case|in|of)$/.test(text.slice(Math.max(0, j - 6), j + 1))
}

/** Index just after the literal (string, template, regex) or comment starting at `i`, or -1. */
function skipLiteral(text: string, i: number): number {
  const c = text[i]
  if (c === "'" || c === '"') {
    let j = i + 1
    while (j < text.length && text[j] !== c) {
      if (text[j] === '\\') j++
      else if (text[j] === '\n') return j
      j++
    }
    return j + 1
  }
  if (c === '`') return templateEnd(text, i)
  if (c === '/' && text[i + 1] === '/') {
    const nl = text.indexOf('\n', i)
    return nl < 0 ? text.length : nl
  }
  if (c === '/' && text[i + 1] === '*') {
    const end = text.indexOf('*/', i + 2)
    return end < 0 ? text.length : end + 2
  }
  if (c === '/' && startsRegex(text, i)) {
    let j = i + 1
    let inClass = false
    while (j < text.length && text[j] !== '\n') {
      if (text[j] === '\\') j++
      else if (text[j] === '[') inClass = true
      else if (text[j] === ']') inClass = false
      else if (text[j] === '/' && !inClass) break
      j++
    }
    j++
    while (j < text.length && /[a-z]/.test(text[j])) j++
    return j
  }
  return -1
}

/** Index of the bracket that closes the one at `open`. */
function closingBracket(text: string, open: number): number {
  const pairs: Record<string, string> = { '(': ')', '{': '}', '[': ']' }
  const stack: string[] = []
  let i = open
  while (i < text.length) {
    const skip = skipLiteral(text, i)
    if (skip >= 0) {
      i = skip
      continue
    }
    const c = text[i]
    if (pairs[c]) stack.push(pairs[c])
    else if (c === ')' || c === '}' || c === ']') {
      stack.pop()
      if (stack.length === 0) return i
    }
    i++
  }
  return text.length - 1
}

interface Template {
  start: number
  end: number
  /** Static text between the interpolations. */
  statics: string
  /** `[start, end)` of each `${…}` expression. */
  interpolations: Array<[number, number]>
}

/** Parses the template literal whose backtick is at `start`. */
function parseTemplate(text: string, start: number): Template {
  const interpolations: Array<[number, number]> = []
  let statics = ''
  let i = start + 1
  while (i < text.length && text[i] !== '`') {
    if (text[i] === '\\') {
      statics += text.slice(i, i + 2)
      i += 2
      continue
    }
    if (text[i] === '$' && text[i + 1] === '{') {
      const close = closingBracket(text, i + 1)
      interpolations.push([i + 2, close])
      i = close + 1
      continue
    }
    statics += text[i]
    i++
  }
  return { start, end: i + 1, statics, interpolations }
}

function templateEnd(text: string, start: number): number {
  return parseTemplate(text, start).end
}

/** Replaces comments with spaces so that offsets and line numbers stay the same. */
function stripComments(text: string): string {
  let out = ''
  let i = 0
  while (i < text.length) {
    const skip = skipLiteral(text, i)
    if (skip >= 0) {
      const chunk = text.slice(i, skip)
      out += chunk.startsWith('//') || chunk.startsWith('/*') ? chunk.replace(/[^\n]/g, ' ') : chunk
      i = skip
      continue
    }
    out += text[i]
    i++
  }
  return out
}

/** Top-level template literals of `text` (not those nested in another template). */
function templatesIn(text: string): Template[] {
  const out: Template[] = []
  let i = 0
  while (i < text.length) {
    if (text[i] === '`') {
      const tpl = parseTemplate(text, i)
      out.push(tpl)
      i = tpl.end
      continue
    }
    const skip = skipLiteral(text, i)
    i = skip >= 0 ? skip : i + 1
  }
  return out
}

const MARKUP = /<[a-zA-Z/!]/

// ── Rule 1: rendered text in HTML strings goes through escapeHtml ─────────────

const TEXT_TOKEN =
  /^(?:name|title|label|unit|units|text|description|notes?|tags?|seriesName|axisValueLabel|displayName|props|properties)$|[a-z0-9](?:Name|Title|Label|Unit|Units|Text|Description)$|_(?:name|title|label|type|unit|units|text)$/

const CHAIN = String.raw`[A-Za-z_$][\w$]*(?:\??\.[A-Za-z_$][\w$]*|\[[^\]]*\])*`

/** Blanks out `escapeHtml(…)` calls, string and template literals in an expression. */
function blankSafeParts(expr: string): string {
  let out = ''
  let i = 0
  while (i < expr.length) {
    if (expr.startsWith('escapeHtml(', i) && (i === 0 || !/[\w$.]/.test(expr[i - 1]))) {
      const close = closingBracket(expr, i + 'escapeHtml'.length)
      out += ' '.repeat(close + 1 - i)
      i = close + 1
      continue
    }
    const skip = skipLiteral(expr, i)
    if (skip >= 0) {
      out += ' '.repeat(skip - i)
      i = skip
      continue
    }
    out += expr[i]
    i++
  }
  return out
}

/** Text-bearing identifiers that an expression renders without escaping. */
function unescapedTokens(expr: string): string[] {
  let rest = blankSafeParts(expr)
  // Object keys (`{ day: x }`) are not rendered.
  rest = rest.replace(/([{,]\s*)[A-Za-z_$][\w$]*\s*:(?!:)/g, '$1')
  // Tests are not rendered: `x ? …`, `x && …`, `x === …`, `… === x`, `!x`.
  rest = rest.replace(new RegExp(String.raw`(${CHAIN})(?:\s*\([^()]*\))?\s*(?:\?(?![.?])|&&|[!=]==?|[<>]=?)`, 'g'), ' ')
  // `=>` is an arrow, not a comparison.
  rest = rest.replace(new RegExp(String.raw`(?:[!=]==?|(?<!=)[<>]=?)\s*(${CHAIN})`, 'g'), ' ')
  rest = rest.replace(new RegExp(String.raw`!\s*(${CHAIN})`, 'g'), ' ')
  return [...rest.matchAll(/[A-Za-z_$][\w$]*/g)].map(m => m[0]).filter(tok => TEXT_TOKEN.test(tok))
}

interface Violation {
  file: string
  line: number
  rule: string
  detail: string
}

function lineAt(text: string, offset: number): number {
  return text.slice(0, offset).split('\n').length
}

/** Reports the text-bearing interpolations of a template rendered as HTML. */
function checkTemplate(text: string, tpl: Template, nested: boolean, file: string, out: Violation[]): void {
  if (!nested && !MARKUP.test(tpl.statics)) return
  for (const [s, e] of tpl.interpolations) {
    const expr = text.slice(s, e)
    const trimmed = expr.trim()
    if (trimmed.startsWith('escapeHtml(') && closingBracket(trimmed, 'escapeHtml'.length) === trimmed.length - 1) {
      continue
    }
    // Templates nested in the interpolation become part of the HTML too.
    for (const inner of templatesIn(expr)) {
      const shifted: Template = {
        ...inner,
        interpolations: inner.interpolations.map(([a, b]) => [a + s, b + s]),
      }
      checkTemplate(text, shifted, true, file, out)
    }
    const tokens = unescapedTokens(expr)
    if (tokens.length > 0) {
      out.push({
        file,
        line: lineAt(text, s),
        rule: 'unescaped text in HTML string',
        detail: `\${${trimmed}} renders ${tokens.join(', ')}`,
      })
    }
  }
}

/** Rule 1 for every markup template and markup concatenation of a file. */
function checkMarkup(text: string, file: string, out: Violation[]): void {
  for (const tpl of templatesIn(text)) checkTemplate(text, tpl, false, file, out)

  // Operands concatenated with a markup string literal.
  let masked = ''
  let i = 0
  while (i < text.length) {
    const skip = skipLiteral(text, i)
    if (skip >= 0) {
      const lit = text.slice(i, skip)
      const markup = (lit.startsWith("'") || lit.startsWith('"')) && MARKUP.test(lit)
      masked += (markup ? 'M' : 'S') + lit.slice(1).replace(/[^\n]/g, ' ')
      i = skip
      continue
    }
    masked += text[i]
    i++
  }
  const concat = new RegExp(String.raw`\bM\s*\+\s*(${CHAIN})|(${CHAIN})\s*\+\s*M\b`, 'g')
  for (const m of masked.matchAll(concat)) {
    const operand = m[1] ?? m[2]
    const tokens = operand.split(/[^\w$]+/).filter(tok => TEXT_TOKEN.test(tok))
    if (tokens.length > 0) {
      out.push({
        file,
        line: lineAt(text, m.index ?? 0),
        rule: 'unescaped text in HTML string',
        detail: `${operand} concatenated with markup`,
      })
    }
  }
}

/** Rule 2: `.setHTML(…)` receives visible markup. */
function checkSetHtml(text: string, file: string, out: Violation[]): void {
  for (const m of text.matchAll(/\.setHTML\(/g)) {
    const open = (m.index ?? 0) + m[0].length - 1
    const arg = text.slice(open + 1, closingBracket(text, open)).trim()
    if (!arg.startsWith('`') && !/^[A-Za-z_$][\w$.]*(?:Html|HTML)\(/.test(arg)) {
      out.push({
        file,
        line: lineAt(text, open),
        rule: 'setHTML argument',
        detail: 'pass a template literal or a …Html builder call',
      })
    }
  }
}

/** `[start, end)` of the body of the function defined at `defStart` (declaration or arrow). */
function functionBody(text: string, defStart: number): [number, number] | null {
  const paren = text.indexOf('(', defStart)
  if (paren < 0) return null
  let i = closingBracket(text, paren) + 1
  const arrow = text.indexOf('=>', i)
  const brace = text.indexOf('{', i)
  // Declaration: `function f(…): T {`; arrow: `(…) => {` or `(…) => expr`.
  if (arrow >= 0 && (brace < 0 || arrow < brace)) {
    i = arrow + 2
    while (/\s/.test(text[i])) i++
    if (text[i] === '{') return [i, closingBracket(text, i) + 1]
    return [i, expressionEnd(text, i, text.length)]
  }
  if (brace < 0) return null
  return [brace, closingBracket(text, brace) + 1]
}

/** Bodies of chart tooltip formatters and of `…Html`/`…HTML`/`…Tooltip` builders. */
function htmlFunctions(text: string): Array<[number, number]> {
  const ranges: Array<[number, number]> = []

  for (const m of text.matchAll(/\btooltip\s*[:=]\s*\{/g)) {
    const open = (m.index ?? 0) + m[0].length - 1
    const close = closingBracket(text, open)
    // Direct `formatter:` properties of the tooltip block (depth 1).
    let depth = 0
    let i = open
    while (i <= close) {
      const skip = skipLiteral(text, i)
      if (skip >= 0) {
        i = skip
        continue
      }
      const c = text[i]
      if (c === '{' || c === '(' || c === '[') depth++
      else if (c === '}' || c === ')' || c === ']') depth--
      else if (depth === 1 && /^formatter\s*:/.test(text.slice(i, i + 20)) && !/[\w$]/.test(text[i - 1])) {
        let v = text.indexOf(':', i) + 1
        while (/\s/.test(text[v])) v++
        const ident = /^([A-Za-z_$][\w$]*)\s*[,}\n]/.exec(text.slice(v))
        if (ident) {
          // The nearest definition before the tooltip block (one file can define
          // the same local name in several components), else the first one.
          const defs = [...text.matchAll(new RegExp(String.raw`(?:const|let|function)\s+${ident[1]}\b`, 'g'))]
          const def = defs.filter(d => (d.index ?? 0) < open).pop() ?? defs[0]
          const body = def ? functionBody(text, def.index ?? 0) : null
          if (body) ranges.push(body)
        } else if (text[v] !== "'" && text[v] !== '"' && text[v] !== '`') {
          const body = functionBody(text, v)
          if (body) ranges.push(body)
        }
      }
      i++
    }
  }

  for (const m of text.matchAll(/(?:\bfunction\s+|\b(?:const|let)\s+)([A-Za-z_$][\w$]*(?:Html|HTML|Tooltip))\b/g)) {
    const body = functionBody(text, m.index ?? 0)
    if (body) ranges.push(body)
  }
  return ranges
}

/**
 * End of the expression that starts at `start`: the first `;`, `,` or closing
 * bracket at depth 0, or a line break that does not continue the expression
 * (no operator before it, no `+`, `?`, `:`, `.`, `&&` or `||` after it).
 */
function expressionEnd(text: string, start: number, limit: number): number {
  let depth = 0
  let i = start
  while (i < limit) {
    const skip = skipLiteral(text, i)
    if (skip >= 0) {
      i = skip
      continue
    }
    const c = text[i]
    if (c === '(' || c === '[' || c === '{') depth++
    else if (c === ')' || c === ']' || c === '}') {
      if (depth === 0) return i
      depth--
    } else if (depth === 0 && (c === ';' || c === ',')) return i
    else if (depth === 0 && c === '\n') {
      const before = text.slice(start, i).trimEnd().slice(-1)
      const after = text.slice(i, limit).trimStart()[0] ?? ''
      if (!/[-+*/%?:=&|,([{<>!]/.test(before) && !/[-+*/%?:.&|]/.test(after)) return i
    }
    i++
  }
  return limit
}

/** `[start, end)` of the block bodies of arrow functions (`=> { … }`) in `expr`. */
function arrowBlocks(expr: string): Array<[number, number]> {
  const out: Array<[number, number]> = []
  let i = 0
  while (i < expr.length) {
    const skip = skipLiteral(expr, i)
    if (skip >= 0) {
      i = skip
      continue
    }
    const arrow = /^=>\s*\{/.exec(expr.slice(i, i + 40))
    if (arrow) {
      const open = i + arrow[0].length - 1
      const close = closingBracket(expr, open)
      out.push([open, close + 1])
      i = close + 1
      continue
    }
    i++
  }
  return out
}

/**
 * Reports the templates and the unescaped text-bearing operands of an
 * expression rendered as HTML. A callback with a block body (`rows.map(r => {
 * … })`) contributes what it returns, not its local computations.
 */
function checkExpression(text: string, [s, e]: [number, number], verb: string, file: string, out: Violation[]): void {
  let expr = text.slice(s, e)
  for (const [a, b] of arrowBlocks(expr)) {
    checkReturnedText(text, [s + a, s + b], file, out)
    expr = expr.slice(0, a) + ' '.repeat(b - a) + expr.slice(b)
  }
  for (const inner of templatesIn(expr)) {
    const shifted: Template = {
      ...inner,
      interpolations: inner.interpolations.map(([a, b]) => [a + s, b + s]),
    }
    checkTemplate(text, shifted, true, file, out)
  }
  const tokens = unescapedTokens(expr)
  if (tokens.length > 0) {
    const shown = expr.trim().replace(/\s+/g, ' ')
    out.push({
      file,
      line: lineAt(text, s),
      rule: 'unescaped text in HTML string',
      detail: `${verb} ${shown.length > 80 ? `${shown.slice(0, 77)}...` : shown}`,
    })
  }
}

const IDENT = /^[A-Za-z_$][\w$]*$/

/**
 * Rule 1 for what such a function returns: its result is HTML even without
 * markup (`return p.name`, `` (p) => `${p.name}: …` ``, `return a + p.name`,
 * `return rows.map(r => r.name).join('')`). A returned variable (`return html`,
 * `return lines.join('<br/>')`) is followed to its initial value, its
 * reassignments, `+=` appends and `push`/`unshift` calls in the same function.
 * Every `+=` of a template or string in the function counts as well.
 */
function checkReturnedText(text: string, [start, end]: [number, number], file: string, out: Violation[]): void {
  const results: Array<[number, number]> = []
  if (text[start] !== '{') results.push([start, end])
  else {
    for (const m of text.slice(start, end).matchAll(/(?<![\w$.])return\s+/g)) {
      const at = start + (m.index ?? 0) + m[0].length
      results.push([at, expressionEnd(text, at, end)])
    }
  }

  const sinks = new Set<string>()
  for (const range of results) {
    const expr = text.slice(...range).trim()
    const plain = blankSafeParts(expr)
    const rendersText =
      expr.includes('`') || plain.includes('+') || /\.join\(/.test(plain) || new RegExp(`^${CHAIN}$`).test(expr)
    if (rendersText) checkExpression(text, range, 'returns', file, out)
    if (IDENT.test(expr)) sinks.add(expr)
    // Also inside the interpolations of a returned template.
    for (const j of expr.matchAll(/(?<![\w$.])([A-Za-z_$][\w$]*)\.join\(/g)) sinks.add(j[1])
  }

  const body = text.slice(start, end)
  for (const name of sinks) {
    const writes = new RegExp(
      String.raw`(?<![\w$.])(?:(?:const|let|var)\s+${name}\b(?:\s*:[^=\n]+)?\s*=(?![=>])|${name}\s*\+?=(?![=>]))\s*`,
      'g',
    )
    for (const m of body.matchAll(writes)) {
      const at = start + (m.index ?? 0) + m[0].length
      checkExpression(text, [at, expressionEnd(text, at, end)], `${name} gets`, file, out)
    }
    for (const m of body.matchAll(new RegExp(String.raw`(?<![\w$.])${name}\.(?:push|unshift)\(`, 'g'))) {
      const open = start + (m.index ?? 0) + m[0].length - 1
      checkExpression(text, [open + 1, closingBracket(text, open)], `${name} gets`, file, out)
    }
  }
  // `x += …` with a template or string: the usual way to build HTML piecewise.
  for (const m of body.matchAll(/(?<![\w$.])([A-Za-z_$][\w$]*)\s*\+=\s*(?=[`'"])/g)) {
    if (sinks.has(m[1])) continue
    const at = start + (m.index ?? 0) + m[0].length
    checkExpression(text, [at, expressionEnd(text, at, end)], `${m[1]} gets`, file, out)
  }
}

// ── Rules 3 and 4 ───────────────────────────────────────────────────────────

const FORBIDDEN =
  /dangerouslySetInnerHTML|\.outerHTML\s*=(?!=)|insertAdjacentHTML|document\.write|createContextualFragment|\bsrcdoc\b|parseFromString(?!\([\w.()]+, 'application\/xml'\))/g

function checkInnerHtml(text: string, file: string, out: Violation[]): void {
  for (const m of text.matchAll(/\.innerHTML\s*\+?=(?!=)/g)) {
    let i = (m.index ?? 0) + m[0].length
    let ok = true
    for (;;) {
      while (/\s/.test(text[i])) i++
      const c = text[i]
      if (c !== "'" && c !== '"' && c !== '`') {
        ok = false
        break
      }
      if (c === '`' && parseTemplate(text, i).interpolations.length > 0) {
        ok = false
        break
      }
      i = skipLiteral(text, i)
      while (/[ \t]/.test(text[i])) i++
      if (text[i] === '+' || (text[i] === '\n' && /^\n\s*\+/.test(text.slice(i)))) {
        i = text.indexOf('+', i) + 1
        continue
      }
      break
    }
    if (!ok) {
      out.push({ file, line: lineAt(text, m.index ?? 0), rule: 'innerHTML', detail: 'assign static markup only' })
    }
  }
}

/** All violations in one source text. */
function scanSource(raw: string, file: string): Violation[] {
  const text = stripComments(raw)
  const out: Violation[] = []
  for (const m of text.matchAll(FORBIDDEN)) {
    out.push({ file, line: lineAt(text, m.index ?? 0), rule: 'forbidden HTML API', detail: m[0] })
  }
  checkInnerHtml(text, file, out)
  checkSetHtml(text, file, out)
  checkMarkup(text, file, out)
  for (const range of htmlFunctions(text)) checkReturnedText(text, range, file, out)
  // A markup template returned by an HTML function is checked twice; report once.
  const seen = new Set<string>()
  return out.filter(v => {
    const key = `${v.line}|${v.rule}|${v.detail}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

// ── Tests ───────────────────────────────────────────────────────────────────

describe('HTML sink guard: scanner', () => {
  const scan = (code: string) => scanSource(code, 'fixture.ts').map(v => `${v.rule}: ${v.detail}`)

  it('flags a name interpolated into popup markup', () => {
    expect(scan('popup.setHTML(`<span>${name}</span>`)')).toEqual([
      'unescaped text in HTML string: ${name} renders name',
    ])
    expect(scan('p.setHTML(`<strong>${props.name}</strong>`)')).toHaveLength(1)
  })

  it('accepts escaped names, numbers and translations', () => {
    expect(scan('popup.setHTML(`<span>${escapeHtml(name)}</span><i>${count} ${t("k")}</i>`)')).toEqual([])
    expect(scan('popup.setHTML(`<b>${title ? escapeHtml(title) : ""}</b>`)')).toEqual([])
    expect(scan("popup.setHTML(`<b>${t('k', { day: escapeHtml(dayLabel) })}</b>`)")).toEqual([])
    expect(scan("popup.setHTML(`<b>${t('k', { v: seg.name })}</b>`)")).toHaveLength(1)
  })

  it('flags names in nested templates and in concatenations', () => {
    expect(scan('popup.setHTML(`<b>${title ? `<i>${title}</i>` : ""}</b>`)')).toHaveLength(1)
    expect(scan("popup.setHTML(`<b>${title ? '<br/>' + title : ''}</b>`)")).toHaveLength(1)
  })

  it('checks tooltip formatters but not axis label formatters', () => {
    const chart = `const option = {
      tooltip: { trigger: 'axis', formatter: (params) => \`<div>\${params[0].seriesName}</div>\` },
      xAxis: { axisLabel: { formatter: (v) => \`\${v.name}\` } },
    }`
    expect(scan(chart)).toEqual(['unescaped text in HTML string: ${params[0].seriesName} renders seriesName'])
  })

  it('follows a tooltip formatter referenced by name', () => {
    const chart = `const tooltipFn = (params) => {
      return \`<b>\${params.name}</b>\`
    }
    const option = { tooltip: { formatter: tooltipFn } }`
    expect(scan(chart)).toHaveLength(1)
  })

  it('checks …Html and …Tooltip builders', () => {
    expect(scan('function poiPopupHtml(p) { return `<b>${p.label}</b>` }')).toHaveLength(1)
    expect(scan('const buildTooltip = (i) => { return `<b>${rows[i].name}</b>` }')).toHaveLength(1)
  })

  it('checks what tooltip formatters return without markup', () => {
    expect(scan('const option = { tooltip: { formatter: (p) => p.name } }')).toEqual([
      'unescaped text in HTML string: returns p.name',
    ])
    expect(scan('const option = { tooltip: { formatter: (p) => `${p.seriesName}: ${p.value}` } }')).toHaveLength(1)
    expect(scan('const option = { tooltip: { formatter: (p) => `${escapeHtml(p.name)}: ${p.value}` } }')).toEqual([])
  })

  it('checks returned concatenations', () => {
    expect(
      scan("const option = { tooltip: { formatter: (p) => { return p.marker + p.seriesName + ': ' + p.value } } }"),
    ).toEqual(["unescaped text in HTML string: returns p.marker + p.seriesName + ': ' + p.value"])
    expect(
      scan('function rowHtml(p) {\n  return (\n    p.marker +\n    p.seriesName +\n    p.value\n  )\n}'),
    ).toHaveLength(1)
    expect(
      scan(
        "const option = { tooltip: { formatter: (p) => { return p.marker + escapeHtml(p.seriesName) + ': ' + p.value } } }",
      ),
    ).toEqual([])
    // Returns that only compare or sort names render nothing.
    expect(
      scan('function rowsHtml(rows) { return rows.sort((a, b) => { return a.name.localeCompare(b.name) }) }'),
    ).toEqual([])
  })

  it('checks arrays joined into the result', () => {
    expect(
      scan("const option = { tooltip: { formatter: (ps) => ps.map(p => p.seriesName).join('<br/>') } }"),
    ).toHaveLength(1)
    const pushed = (value: string) =>
      `function rowsHtml(rows) {\n  const lines = []\n  for (const r of rows) lines.push(\`\${${value}}: \${r.value}\`)\n  return lines.join('<br/>')\n}`
    expect(scan(pushed('r.name'))).toEqual(['unescaped text in HTML string: ${r.name} renders name'])
    expect(scan(pushed('escapeHtml(r.name)'))).toEqual([])
    const inTemplate = (value: string) =>
      `const option = { tooltip: { formatter: (ps) => {\n  const lines = ps.map(p => \`\${${value}}: \${p.value}\`)\n  return \`<b>\${ps[0].axisValue}</b><br/>\${lines.join('<br/>')}\`\n} } }`
    expect(scan(inTemplate('p.seriesName'))).toEqual([
      'unescaped text in HTML string: ${p.seriesName} renders seriesName',
    ])
    expect(scan(inTemplate('escapeHtml(p.seriesName)'))).toEqual([])
    // A callback with a block body counts with what it returns.
    const mapped = (value: string) =>
      `function rowsHtml(rows, unit) {\n  const lines = rows.map(r => {\n    const v = fmt(r.value, unit)\n    return \`\${${value}}: \${v}\`\n  })\n  return lines.join('<br/>')\n}`
    expect(scan(mapped('r.name'))).toEqual(['unescaped text in HTML string: ${r.name} renders name'])
    expect(scan(mapped('escapeHtml(r.name)'))).toEqual([])
    expect(scan("function rowsHtml(p) {\n  const lines = [p.title]\n  return lines.join('<br/>')\n}")).toEqual([
      'unescaped text in HTML string: lines gets [p.title]',
    ])
    // An array that is not part of the result is not followed.
    expect(
      scan('function rowsHtml(rows) {\n  const names = []\n  names.push(rows[0].name)\n  return `${names.length}`\n}'),
    ).toEqual([])
  })

  it('checks text appended with +=', () => {
    const appended = (value: string) =>
      `const option = { tooltip: { formatter: (p) => {\n  let html = ''\n  html += \`\${${value}}: \${p.value}\`\n  return html\n} } }`
    expect(scan(appended('p.seriesName'))).toEqual([
      'unescaped text in HTML string: ${p.seriesName} renders seriesName',
    ])
    expect(scan(appended('escapeHtml(p.seriesName)'))).toEqual([])
    expect(scan("function rowHtml(p) {\n  let s = ''\n  s += p.unitLabel\n  return s\n}")).toEqual([
      'unescaped text in HTML string: s gets p.unitLabel',
    ])
    expect(
      scan("function rowHtml(p) {\n  let extra = ''\n  extra += `${p.unitLabel}`\n  return `<b>${p.value}</b>`\n}"),
    ).toHaveLength(1)
    // Outside tooltip formatters and HTML builders the text is not HTML.
    expect(scan("function rowText(p) {\n  let s = ''\n  s += `${p.name}`\n  return s\n}")).toEqual([])
  })

  it('requires setHTML to receive visible markup', () => {
    expect(scan('popup.setHTML(html)')).toEqual(['setHTML argument: pass a template literal or a …Html builder call'])
    expect(scan('popup.setHTML(poiPopupHtml(props))')).toEqual([])
  })

  it('allows static innerHTML only', () => {
    expect(scan("el.innerHTML = ''")).toEqual([])
    expect(scan("el.innerHTML =\n  '<svg>' +\n  '</svg>'")).toEqual([])
    expect(scan('el.innerHTML = `<b>${x}</b>`')).toEqual(['innerHTML: assign static markup only'])
    expect(scan('el.innerHTML = label')).toEqual(['innerHTML: assign static markup only'])
  })

  it('flags other HTML parsing APIs', () => {
    expect(scan('el.insertAdjacentHTML("beforeend", s)')).toHaveLength(1)
    expect(scan('<div dangerouslySetInnerHTML={{ __html: s }} />')).toHaveLength(1)
    expect(scan("new DOMParser().parseFromString(s, 'text/html')")).toHaveLength(1)
    expect(scan('new DOMParser().parseFromString(s, type)')).toHaveLength(1)
    expect(scan("new DOMParser().parseFromString(s.trim(), 'application/xml')")).toEqual([])
  })
})

describe('HTML sink guard: source tree', () => {
  it('renders data in HTML strings only through escapeHtml', () => {
    // `src/test/` holds test support code, which parses HTML on purpose.
    const files = sourceFiles(SRC).filter(path => !relative(SRC, path).startsWith(`test${sep}`))
    const violations = files.flatMap(path =>
      scanSource(readFileSync(path, 'utf8'), relative(SRC, path).split(sep).join('/')),
    )
    expect(violations.map(v => `${v.file}:${v.line} ${v.rule}: ${v.detail}`)).toEqual([])
    // The scan reads the whole source tree; under coverage (CI) it takes
    // several times as long as without.
  }, 30_000)
})
