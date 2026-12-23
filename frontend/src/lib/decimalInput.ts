/**
 * Parses a number typed in any UI language: comma or point as decimal
 * separator, optional leading minus (also U+2212), no grouping. Returns null
 * for anything else.
 */
export function parseDecimalInput(text: string): number | null {
  const s = text.trim().replace(/^−/, '-')
  if (!/^[-+]?(\d+([.,]\d*)?|[.,]\d+)$/.test(s)) return null
  const n = Number(s.replace(',', '.'))
  return Number.isFinite(n) ? n : null
}
