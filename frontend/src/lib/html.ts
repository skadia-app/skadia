/**
 * Text for HTML strings that the browser parses as markup: map popup bodies
 * (`Popup.setHTML`) and chart tooltip formatters, which return HTML.
 *
 * Every name, title, label or unit taken from data goes through
 * `escapeHtml` before it is placed in such a string, so it is shown as the
 * text it is. `htmlSinks.guard.test.ts` checks this across the source tree.
 */

const HTML_ESCAPES: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
}

/**
 * Escapes a value for element content and for quoted attribute values.
 * `null` and `undefined` become an empty string.
 */
export function escapeHtml(value: string | number | boolean | null | undefined): string {
  if (value == null) return ''
  return String(value).replace(/[&<>"']/g, c => HTML_ESCAPES[c])
}

/** A link as HTML. Text and address are shown as they are, also when they contain markup. */
export function htmlLink(text: string, url: string): string {
  return `<a href="${escapeHtml(url)}">${escapeHtml(text)}</a>`
}
