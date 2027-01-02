import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/lib/auth', () => ({
  getToken: () => 'test-token',
}))

import {
  GEODATA_VERSION_PARAM,
  isAuthenticatedTilePath,
  mapRequestTransform,
  setGeodataVersion,
} from './mapRequestTransform'

const basemapTile = (query: string) => `${window.location.origin}/api/v1/tiles/basemap/7/68/44${query}`

describe('mapRequestTransform', () => {
  afterEach(() => {
    setGeodataVersion(null)
  })

  it('keeps the basemap revision parameter when it sets the geodata version', () => {
    setGeodataVersion(42)

    const out = new URL(mapRequestTransform(basemapTile('?mr=m17.1')).url)

    expect(out.searchParams.get('mr')).toBe('m17.1')
    expect(out.searchParams.get(GEODATA_VERSION_PARAM)).toBe('42')
  })

  it('replaces a stale geodata version and keeps the revision parameter', () => {
    setGeodataVersion(43)

    const out = new URL(mapRequestTransform(basemapTile('?mr=l1733700000123456789-52428800.1&v=1')).url)

    expect(out.searchParams.get('mr')).toBe('l1733700000123456789-52428800.1')
    expect(out.searchParams.getAll(GEODATA_VERSION_PARAM)).toEqual(['43'])
  })

  it('leaves the URL unchanged without a geodata version', () => {
    const url = basemapTile('?mr=m17.1')

    const out = mapRequestTransform(url)

    expect(out.url).toBe(url)
    expect(out.headers).toEqual({ Authorization: 'Bearer test-token' })
  })

  it.each(['7', 'user/7'])('signs in for the tiles of map layer %s and leaves their version alone', layer => {
    setGeodataVersion(42)
    const url = `${window.location.origin}/api/v1/map-layers/${layer}/tiles/3/4/2?tv=abc`

    expect(mapRequestTransform(url)).toEqual({ url, headers: { Authorization: 'Bearer test-token' } })
    expect(isAuthenticatedTilePath(url)).toBe(true)
  })

  it('signs in for coverage tiles and leaves their version alone', () => {
    setGeodataVersion(42)
    const url = '/api/v1/coverage/tiles/noise/10/535/362.png?b=1700000000&v=9'

    expect(mapRequestTransform(url)).toEqual({ url, headers: { Authorization: 'Bearer test-token' } })
    expect(isAuthenticatedTilePath(url)).toBe(true)
  })

  it.each([
    '/api/v1/geo-notices/weather/tiles/7/67/44?state=abc',
    '/api/v1/geo-notices/tiles/7/67/44?state=abc',
    '/api/v1/geo-notices/avalanche/tiles/7/67/44?state=abc',
  ])('signs in for tiles with notices: %s', url => {
    setGeodataVersion(42)
    expect(mapRequestTransform(url)).toEqual({ url, headers: { Authorization: 'Bearer test-token' } })
    expect(isAuthenticatedTilePath(url)).toBe(true)
  })

  it('signs in for the tiles with what others see and leaves their address alone', () => {
    setGeodataVersion(42)
    const url = `${window.location.origin}/api/v1/shared-map/tiles/8/135/91?sport_type=hiking`

    expect(mapRequestTransform(url)).toEqual({ url, headers: { Authorization: 'Bearer test-token' } })
    expect(isAuthenticatedTilePath(url)).toBe(true)
  })

  it.each([
    'https://tiles.example.invalid/api/v1/geo-notices/weather/tiles/7/67/44',
    'https://tiles.example.invalid/api/v1/geo-notices/avalanche/tiles/7/67/44',
    'https://tiles.example.invalid/api/v1/shared-map/tiles/8/135/91',
    'https://tiles.example.invalid/api/v1/coverage/tiles/noise/10/535/362.png',
    'https://tiles.example.invalid/api/v1/map-layers/7/tiles/3/4/2',
    `${window.location.origin}/api/v1/map-layers/7`,
    `${window.location.origin}/api/v1/map-layers/user/7`,
    `${window.location.origin}/api/v1/map-layers/users/7/tiles/3/4/2`,
    `${window.location.origin}/api/v1/map-layers/../users/7/tiles/3/4/2`,
    `${window.location.origin}/other/api/v1/map-layers/7/tiles/3/4/2`,
    'https://',
  ])('sends no token to %s', url => {
    expect(mapRequestTransform(url)).toEqual({ url })
    expect(isAuthenticatedTilePath(url)).toBe(false)
  })

  it('does not touch requests to other origins', () => {
    setGeodataVersion(42)
    const url = 'https://tiles.example.invalid/api/v1/tiles/basemap/7/68/44?mr=m17.1'

    const out = mapRequestTransform(url)

    expect(out).toEqual({ url })
  })
})
