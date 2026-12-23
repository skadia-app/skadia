import { describe, expect, it } from 'vitest'
import { formatDateLong } from './formatDate'

describe('formatDateLong', () => {
  it('writes the day without a leading zero', () => {
    expect(formatDateLong('2026-03-02', 'de')).toBe('2. März 2026')
    expect(formatDateLong('2026-03-02', 'en')).toBe('March 2, 2026')
  })
})
