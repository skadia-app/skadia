import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { renderAgentCode } from './agentCodes'

describe('renderAgentCode', () => {
  const t = i18n.getFixedT('de')
  const ex = { exists: (key: string) => i18n.exists(key, { lng: 'de' }) }

  it('falls back without a code', () => {
    expect(renderAgentCode(t, ex, undefined, undefined, 'raw')).toBe('raw')
  })

  it('falls back for unknown codes', () => {
    expect(renderAgentCode(t, ex, 'no_such_code', {}, 'raw')).toBe('raw')
  })

  it('interpolates params', () => {
    expect(renderAgentCode(t, ex, 'hop', { n: 2, max: 8 }, 'x')).toBe('Schritt 2/8')
  })

  it('picks the retry variant of rate_limited only with retry_after_s', () => {
    expect(renderAgentCode(t, ex, 'rate_limited', { retry_after_s: 12 }, 'x')).toContain('12 s')
    expect(renderAgentCode(t, ex, 'rate_limited', undefined, 'x')).not.toContain('{{')
    expect(renderAgentCode(t, ex, 'rate_limited', undefined, 'x')).not.toContain(' s ')
  })

  it('picks the named variant of create_missing_object and translates the object', () => {
    expect(renderAgentCode(t, ex, 'create_missing_object', { object: 'tag', name: 'Intervalle' }, 'x')).toContain(
      '„Intervalle“ (Tag)',
    )
    expect(renderAgentCode(t, ex, 'create_missing_object', { object: 'tag' }, 'x')).toContain('Dieser Eintrag (Tag)')
  })

  it('keeps unknown catalog values raw', () => {
    expect(renderAgentCode(t, ex, 'create_missing_object', { object: 'route' }, 'x')).toContain('route')
  })
})
