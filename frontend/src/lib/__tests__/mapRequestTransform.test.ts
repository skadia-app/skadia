import { beforeEach, describe, expect, it, vi } from 'vitest'

const getTokenMock = vi.fn<() => string | null>()

vi.mock('@/lib/auth', () => ({
  getToken: () => getTokenMock(),
}))

import { getTileBaseUrl, mapRequestTransform } from '@/lib/mapRequestTransform'

describe('mapRequestTransform', () => {
  beforeEach(() => {
    getTokenMock.mockReset()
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
})
