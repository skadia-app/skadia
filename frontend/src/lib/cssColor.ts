/**
 * Colors chosen by users (tags, privacy zones, custom maps and their markers)
 * are stored as hex colors. The server checks new values; values stored
 * before that check, or received from elsewhere, go through `safeCssColor`
 * before they are placed in a style, so a value that is not a color cannot
 * add style declarations or load anything.
 *
 * Set the result as a single color property (`el.style.backgroundColor = …`,
 * `borderTopColor`, `color`), not inside a `cssText` string
 * (`cssText.guard.test.ts` keeps style strings static) and not as a
 * shorthand such as `background`, which also accepts `url(…)`.
 */

/** Defaults the server uses for an empty color. */
export const DEFAULT_TAG_COLOR = '#6366F1'
export const DEFAULT_PRIVACY_ZONE_COLOR = '#F97316'
export const DEFAULT_CUSTOM_MAP_COLOR = '#F97316'

const HEX_COLOR = /^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$/

/** True for a hex color `#RGB` or `#RRGGBB`, the format users store. */
export function isHexColor(value: unknown): value is string {
  return typeof value === 'string' && HEX_COLOR.test(value)
}

/** Returns `value` when it is a hex color `#RGB` or `#RRGGBB`, otherwise `fallback`. */
export function safeCssColor(value: unknown, fallback: string): string {
  return isHexColor(value) ? value : fallback
}

/** The color a custom map marker is shown in: its own, otherwise the color of its map. */
export function customMarkerColor(markerColor: unknown, mapColor: unknown): string {
  return safeCssColor(markerColor, safeCssColor(mapColor, DEFAULT_CUSTOM_MAP_COLOR))
}

export function luminance(hex: string): number {
  const width = hex.length === 4 ? 1 : 2
  const channel = (index: number) => {
    const start = 1 + width * index
    const s = parseInt(hex.slice(start, start + width), 16) / (width === 1 ? 15 : 255)
    return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4)
  }
  const r = channel(0)
  const g = channel(1)
  const b = channel(2)
  if (isNaN(r) || isNaN(g) || isNaN(b)) return 1
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

// Black and white have equal contrast at the geometric mean of their adjusted luminances.
export function contrastingText(background: string): '#000000' | '#ffffff' {
  return luminance(background) + 0.05 >= Math.sqrt(0.05 * 1.05) ? '#000000' : '#ffffff'
}
