import { describe, expect, it } from 'vitest'
import { accentForeground, customMarkerColor, DEFAULT_CUSTOM_MAP_COLOR, isHexColor, safeCssColor } from './cssColor'

describe('safeCssColor', () => {
  it('keeps hex colors', () => {
    for (const c of ['#abc', '#ABC', '#6366F1', '#a1b2c3']) {
      expect(isHexColor(c)).toBe(true)
      expect(safeCssColor(c, '#000000')).toBe(c)
    }
  })

  it('replaces everything else with the fallback', () => {
    const values: unknown[] = [
      '',
      'red',
      '#12',
      '#1234',
      '#12345',
      '#1234567',
      '#11223344',
      ' #123456',
      '#123456 ',
      '#123456;background-image:url(https://example.invalid/x)',
      'red;background:url(x)',
      'url(https://example.invalid/x)',
      'rgb(1,2,3)',
      'var(--x)',
      '#abc\n',
      null,
      undefined,
      42,
      {},
    ]
    for (const v of values) {
      expect(isHexColor(v)).toBe(false)
      expect(safeCssColor(v, '#F97316')).toBe('#F97316')
    }
  })
})

describe('customMarkerColor', () => {
  it('uses the marker color, else the map color, else the default', () => {
    expect(customMarkerColor('#00aa00', '#2244ff')).toBe('#00aa00')
    expect(customMarkerColor(null, '#2244ff')).toBe('#2244ff')
    expect(customMarkerColor('red', '#2244ff')).toBe('#2244ff')
    expect(customMarkerColor(undefined, 'blue')).toBe(DEFAULT_CUSTOM_MAP_COLOR)
  })
})

describe('accentForeground', () => {
  it('keeps white on the standard orange and similar fills', () => {
    for (const background of ['#F97316', '#FB923C', '#EA580C', '#22C55E', '#3B82F6', '#0000FF', '#000']) {
      expect(accentForeground(background)).toBe('#ffffff')
    }
  })

  it('takes black on fills too bright for white', () => {
    for (const background of ['#FFFF00', '#FCD34D', '#F59E0B', '#4ADE80', '#fff']) {
      expect(accentForeground(background)).toBe('#000000')
    }
  })

  it('keeps black on a hover fill while it stays clearly readable', () => {
    expect(accentForeground('#D97706', '#000000')).toBe('#000000')
    expect(accentForeground('#757575', '#000000')).toBe('#000000')
    expect(accentForeground('#707070', '#000000')).toBe('#ffffff')
    expect(accentForeground('#FFFF00', '#ffffff')).toBe('#000000')
  })
})
