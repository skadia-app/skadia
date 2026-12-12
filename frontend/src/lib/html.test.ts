import { describe, expect, it } from 'vitest'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'
import { escapeHtml } from './html'

describe('escapeHtml', () => {
  it('escapes the characters that start markup or end an attribute value', () => {
    expect(escapeHtml(`<a href="x" title='y'>Tom & Jerry</a>`)).toBe(
      '&lt;a href=&quot;x&quot; title=&#39;y&#39;&gt;Tom &amp; Jerry&lt;/a&gt;',
    )
  })

  it('keeps text without special characters and formats other values', () => {
    expect(escapeHtml('Example ridge · 2,100 m')).toBe('Example ridge · 2,100 m')
    expect(escapeHtml(42)).toBe('42')
    expect(escapeHtml(null)).toBe('')
    expect(escapeHtml(undefined)).toBe('')
  })

  it('shows escaped markup as literal text in element content and attributes', () => {
    expectMarkupNameAsText(`<span title="${escapeHtml(MARKUP_NAME)}">${escapeHtml(MARKUP_NAME)}</span>`)
  })
})
