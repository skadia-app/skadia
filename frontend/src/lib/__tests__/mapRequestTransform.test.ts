import { beforeEach, describe, expect, it, vi } from 'vitest'

const getTokenMock = vi.fn<() => string | null>()

vi.mock('@/lib/auth', () => ({
  getToken: () => getTokenMock(),
}))

import { getTileBaseUrl, mapRequestTransform, parseGeodataVersion, setGeodataVersion } from '@/lib/mapRequestTransform'

describe('mapRequestTransform', () => {
  beforeEach(() => {
    getTokenMock.mockReset()
    setGeodataVersion(undefined)
  })

  it('returns the absolute same-origin tile proxy base URL', () => {
    expect(getTileBaseUrl()).toBe(`${window.location.origin}/api/v1/tiles`)
  })

  it('attaches the bearer token for same-origin absolute tile proxy URLs', () => {
    getTokenMock.mockReturnValue('secret-token')
    const url = `${window.location.origin}/api/v1/tiles/basemap/10/529/349`
    expect(mapRequestTransform(url)).toEqual({
      url,
      headers: { Authorization: 'Bearer secret-token' },
    })
  })

  it('resolves relative tile proxy URLs against the current origin', () => {
    getTokenMock.mockReturnValue('secret-token')
    const url = '/api/v1/tiles/heatmap_lines/10/529/349?user_id=u1'
    expect(mapRequestTransform(url)).toEqual({
      url,
      headers: { Authorization: 'Bearer secret-token' },
    })
  })

  it('does not attach the bearer token to a foreign host with the same tile path', () => {
    getTokenMock.mockReturnValue('secret-token')
    const url = 'https://evil.example/api/v1/tiles/basemap/10/529/349'
    expect(mapRequestTransform(url)).toEqual({ url })
  })

  it('does not attach the bearer token to same-origin non-tile paths', () => {
    getTokenMock.mockReturnValue('secret-token')
    const glyphUrl = `${window.location.origin}/basemap-assets/v4-abc/fonts/Noto%20Sans%20Regular/0-255.pbf`
    expect(mapRequestTransform(glyphUrl)).toEqual({ url: glyphUrl })

    const siblingPrefixUrl = `${window.location.origin}/api/v1/tiles-other/1/2/3`
    expect(mapRequestTransform(siblingPrefixUrl)).toEqual({ url: siblingPrefixUrl })
  })

  it('omits headers when no auth token is present', () => {
    getTokenMock.mockReturnValue(null)
    const url = `${window.location.origin}/api/v1/tiles/basemap`
    expect(mapRequestTransform(url)).toEqual({ url })
  })

  it('appends the geodata version to tile proxy requests', () => {
    getTokenMock.mockReturnValue('secret-token')
    setGeodataVersion(42)
    expect(mapRequestTransform(`${window.location.origin}/api/v1/tiles/waters`)).toEqual({
      url: `${window.location.origin}/api/v1/tiles/waters?v=42`,
      headers: { Authorization: 'Bearer secret-token' },
    })
    expect(mapRequestTransform('/api/v1/tiles/heatmap_lines/10/529/349?user_id=u1&v=7').url).toBe(
      `${window.location.origin}/api/v1/tiles/heatmap_lines/10/529/349?user_id=u1&v=42`,
    )
  })

  it('appends the version without a token and never to other hosts or paths', () => {
    getTokenMock.mockReturnValue(null)
    setGeodataVersion(3)
    expect(mapRequestTransform('/api/v1/tiles/waters/1/2/3')).toEqual({
      url: `${window.location.origin}/api/v1/tiles/waters/1/2/3?v=3`,
    })
    const foreign = 'https://evil.example/api/v1/tiles/basemap/10/529/349'
    expect(mapRequestTransform(foreign)).toEqual({ url: foreign })
    const glyphs = `${window.location.origin}/basemap-assets/fonts/0-255.pbf`
    expect(mapRequestTransform(glyphs)).toEqual({ url: glyphs })
  })

  it('accepts only non-negative integer versions', () => {
    expect(parseGeodataVersion(5)).toBe(5)
    expect(parseGeodataVersion('12')).toBe(12)
    expect(parseGeodataVersion(0)).toBe(0)
    expect(parseGeodataVersion(-1)).toBeNull()
    expect(parseGeodataVersion(1.5)).toBeNull()
    expect(parseGeodataVersion('')).toBeNull()
    expect(parseGeodataVersion(undefined)).toBeNull()
  })
})
