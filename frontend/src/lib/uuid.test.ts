import { describe, expect, it } from 'vitest'
import { canonicalUuid, sameId } from './uuid'

const upper = 'AAAAAAAA-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
const lower = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'

describe('ids', () => {
  it('compares them without regard to case', () => {
    expect(sameId(upper, lower)).toBe(true)
    expect(sameId('a', 'b')).toBe(false)
  })

  it('writes a UUID in lower case and leaves other text alone', () => {
    expect(canonicalUuid(` ${upper} `)).toBe(lower)
    expect(canonicalUuid('Tag-One')).toBe('Tag-One')
  })
})
