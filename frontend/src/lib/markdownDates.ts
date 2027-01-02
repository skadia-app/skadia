import { isCalendarDay } from '@/lib/dateUtils'
import { fmtDateCompact } from '@/lib/format'

/** The parts of a Markdown syntax tree this plugin reads. */
interface MarkdownNode {
  type: string
  value?: string
  children?: MarkdownNode[]
  position?: { start: { offset?: number }; end: { line: number; offset?: number } }
}

export interface MarkdownDateOptions {
  locale: string
  /** More text may follow, so the last block can still change. */
  streaming?: boolean
}

// A day is a date only on its own. Joined to other characters it is part of a
// file name, an identifier, a path or an address, and before a time it is part of
// a timestamp. Text in square brackets is matched first and left alone: an address
// at the end of the answer can turn it into a link.
const WORD = String.raw`[\p{L}\p{N}_]`
const JOINT = String.raw`[-./:@\\+#=&?%$]`
const DAY = String.raw`\d{4}-\d{2}-\d{2}`
const DATE = new RegExp(
  String.raw`[\[\]]|(?<!${WORD}\(?|${JOINT})${DAY}(?!${WORD}|[/\\([]|~|-\(|\s+\d{1,2}:\d{2}|[)\]]*${JOINT}+${WORD})`,
  'gu',
)
const ANY_DAY = new RegExp(DAY, 'g')

const BLOCKS = new Set(['paragraph', 'heading', 'tableCell'])
const LINKS = new Set(['link', 'linkReference'])

/**
 * Formats the days of a block. Emphasis does not separate the parts of a name or a timestamp. `source` is the block as
 * it was written.
 */
function formatBlock(block: MarkdownNode, locale: string, source: string) {
  const parts: { node: MarkdownNode; start: number }[] = []
  let text = ''
  const read = (node: MarkdownNode) => {
    if (node.type === 'text') {
      parts.push({ node, start: text.length })
      text += node.value ?? ''
    } else if (node.children && !LINKS.has(node.type)) {
      node.children.forEach(read)
    } else {
      // Stands for code, a link or an image.
      text += '\ufffc'
    }
  }
  read(block)

  const starts: number[] = []
  const brackets: number[] = []
  for (const match of text.matchAll(DATE)) {
    // Remember the candidates before each opening bracket. A matching closing
    // bracket discards those inside, including any nested brackets. An unmatched
    // bracket leaves the candidates alone.
    if (match[0] === '[') brackets.push(starts.length)
    else if (match[0] === ']') {
      const start = brackets.pop()
      if (start !== undefined) starts.length = start
    } else if (isCalendarDay(match[0])) starts.push(match.index)
  }
  // The text no longer shows which brackets were escaped, and those form no pair.
  // Any of the others can then be the ends of a link.
  const open = /\\[[\]]/.test(source) ? text.indexOf('[') : -1
  const close = text.lastIndexOf(']')
  const dates = new Set(open < 0 ? starts : starts.filter(start => start < open || start > close))
  if (dates.size === 0) return
  for (const { node, start } of parts) {
    node.value = node.value?.replace(ANY_DAY, (day, index: number) =>
      dates.has(start + index) ? fmtDateCompact(day, 'UTC', locale) : day,
    )
  }
}

/**
 * Remark plugin that shows days written as YYYY-MM-DD in the date format of the
 * locale. It changes the rendered text only. Code, links, text in square
 * brackets, file names, identifiers, timestamps and days that do not exist stay
 * as they are.
 *
 * While the text is streaming, a block stays as it was written until the line
 * after it is complete. Before that, the line can still belong to the block.
 */
export function markdownDates({ locale, streaming = false }: MarkdownDateOptions) {
  return (tree: MarkdownNode, file?: { value: unknown }) => {
    const written = String(file?.value ?? '')
    const lastLine = tree.position?.end.line ?? 0
    const visit = (node: MarkdownNode) => {
      if (!BLOCKS.has(node.type)) node.children?.forEach(visit)
      else if (!streaming || (node.position?.end.line ?? lastLine) + 1 < lastLine) {
        formatBlock(node, locale, written.slice(node.position?.start.offset, node.position?.end.offset))
      }
    }
    visit(tree)
  }
}
