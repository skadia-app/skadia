import { describe, expect, it } from 'vitest'

import { ACCENT_PALETTE, applyAccentColor } from './accentColor'

const WHITE = '#ffffff'
const BLACK = '#000000'

// The text color on buttons, badges and the avatar, per palette fill: [light theme, dark theme].
// This is a deliberate visual choice, not a leftover: white is kept on most fills although
// black would measure a higher contrast, because white reads better there. If this test fails,
// the look of the whole interface changes. Do not just update the table to make it pass: agree on
// the new look first and compare both themes visually.
const TEXT_ON_ACCENT: Record<string, [string, string]> = {
  '#F97316': [WHITE, WHITE], // orange, the default
  '#F59E0B': [BLACK, BLACK], // amber
  '#22C55E': [WHITE, BLACK], // green
  '#06B6D4': [WHITE, BLACK], // cyan
  '#3B82F6': [WHITE, WHITE], // blue
  '#6366F1': [WHITE, WHITE], // indigo
  '#8B5CF6': [WHITE, WHITE], // violet
  '#EC4899': [WHITE, WHITE], // pink
  '#EF4444': [WHITE, WHITE], // red
}

function textColors(entry: (typeof ACCENT_PALETTE)[number]) {
  applyAccentColor(entry)
  const css = document.getElementById('skadia-accent-override')!.textContent!
  const read = (name: string) => [...css.matchAll(new RegExp(`${name}: (#\\w+)`, 'g'))].map(match => match[1])
  return { css, rest: read('--accent-foreground'), hover: read('--accent-hover-foreground') }
}

describe('text color on accent fills', () => {
  it('stays as agreed for every palette color in both themes', () => {
    const actual = Object.fromEntries(ACCENT_PALETTE.map(entry => [entry.shade500, textColors(entry).rest]))

    expect(actual).toEqual(TEXT_ON_ACCENT)
  })

  it('applies it to buttons, badges and switch thumbs', () => {
    const { css } = textColors(ACCENT_PALETTE[0])
    const lines = css.split('\n').map(line => line.trim())

    expect(lines).toContain(
      '[class~="bg-accent-DEFAULT"], [class~="bg-orange-500"] { color: var(--accent-foreground) !important; }',
    )
    expect(lines).toContain(
      '[role="switch"][aria-checked="true"] span { background-color: var(--accent-foreground) !important; }',
    )
    expect(css).toMatch(/:hover \{ color: var\(--accent-hover-foreground\) !important; \}/)
    // The default orange itself, so that a darker fill does not slip in unnoticed.
    expect(css).toMatch(/:root:not\(\.dark\) \{\s+--color-accent-DEFAULT: #F97316 /)
    expect(css).toMatch(/\.dark \{\s+--color-accent-DEFAULT: #FB923C /)
  })

  it('does not switch on hover for any palette color', () => {
    for (const entry of ACCENT_PALETTE) {
      const { rest, hover } = textColors(entry)

      expect(hover, entry.shade500).toEqual(rest)
    }
  })
})
