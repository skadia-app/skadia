import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { templatePreview, unknownTemplateTokens, type TemplatePreviewOptions } from '../templatePreview'

const cases: {
  name: string
  input: Record<string, unknown>
  options?: TemplatePreviewOptions
  template: string
  want: string
}[] = JSON.parse(readFileSync('../services/api/internal/rules/testdata/template_v2.json', 'utf8'))

describe('rule template preview', () => {
  it.each(cases)('$name', ({ template, input, options, want }) => {
    expect(templatePreview(template, input, options)).toBe(want)
  })
  it('identifies unknown tokens once, including fallback forms', () => {
    expect(unknownTemplateTokens('{city|x} {bogus} {bogus|ok} { gear_id } {avg_power_w}')).toEqual(['bogus', 'gear_id'])
  })
  it('keeps complete code points at both length limits', () => {
    const title = '🚴'.repeat(4001)
    expect(templatePreview('{title}', { title })).toBe('🚴'.repeat(255))
    expect(templatePreview('{title}', { title }, { multiline: true })).toBe('🚴'.repeat(4000))
  })
})
