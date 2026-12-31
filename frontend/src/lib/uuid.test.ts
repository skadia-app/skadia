import { afterEach, describe, expect, it, vi } from 'vitest'
import { canonicalUuid, newUuid, sameId } from './uuid'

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

/** A version 4 UUID of the RFC 9562 variant, in the spelling `crypto.randomUUID` returns. */
const V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

describe('newUuid', () => {
  const webCrypto = globalThis.crypto
  const getRandomValues = webCrypto.getRandomValues.bind(webCrypto)

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('uses the browser generator where it exists', () => {
    const native = '11111111-2222-4333-8444-555555555555'
    vi.stubGlobal('crypto', { randomUUID: () => native, getRandomValues })
    expect(newUuid()).toBe(native)
  })

  it('builds distinct version 4 UUIDs where only getRandomValues exists, as on plain HTTP', () => {
    vi.stubGlobal('crypto', { getRandomValues })
    const ids = Array.from({ length: 1000 }, () => newUuid())
    for (const id of ids) expect(id).toMatch(V4)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it.each([
    [0x00, '00000000-0000-4000-8000-000000000000'],
    [0xff, 'ffffffff-ffff-4fff-bfff-ffffffffffff'],
  ])('sets only the version and variant bits of the random bytes (%i)', (byte, expected) => {
    vi.stubGlobal('crypto', { getRandomValues: (bytes: Uint8Array) => bytes.fill(byte) })
    expect(newUuid()).toBe(expected)
  })
})
