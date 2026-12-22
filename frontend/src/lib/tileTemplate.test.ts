import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  changedTileTemplateError,
  clampTileZoom,
  hasTileZoomRange,
  lowestTileZoom,
  usesTileExtent,
  expandSwitch,
  fillTileTemplate,
  mapTileAddresses,
  type TileCoordinate,
  tileTemplateError,
  translateTileTemplate,
} from './tileTemplate'

// Also read by the API tests, so both sides accept and reject the same addresses.
const cases: {
  valid: { name: string; template: string; tiles: (TileCoordinate & { url: string })[] }[]
  invalid: { name: string; template: string; code: string }[]
  /** Addresses the Skadia server loads; the code is empty for valid ones. */
  proxied: { name: string; template: string; code: string }[]
} = JSON.parse(readFileSync('../services/api/internal/model/testdata/tile_templates.json', 'utf8'))

describe('expandSwitch', () => {
  it('returns single template when no switch', () => {
    expect(expandSwitch('https://t.example.org/{z}/{x}/{y}.png')).toEqual(['https://t.example.org/{z}/{x}/{y}.png'])
  })
  it('expands every name, also longer ones', () => {
    expect(expandSwitch('https://tiles.example.org/{switch:q1,q2,q3}/{z}/{x}/{y}.png')).toEqual([
      'https://tiles.example.org/q1/{z}/{x}/{y}.png',
      'https://tiles.example.org/q2/{z}/{x}/{y}.png',
      'https://tiles.example.org/q3/{z}/{x}/{y}.png',
    ])
  })
})

describe('tileTemplateError', () => {
  it.each(cases.valid)('accepts $name', ({ template }) => {
    expect(tileTemplateError(template, false)).toBeNull()
  })

  it.each(cases.invalid)('rejects $name', ({ template, code }) => {
    // The API has this code for style addresses, where the Skadia server cannot help.
    expect(tileTemplateError(template, false)).toBe(code === 'https_required' ? 'proxy_required' : code)
  })

  it.each(cases.proxied)('checks $name for the Skadia server', ({ template, code }) => {
    expect(tileTemplateError(template, true)).toBe(code || null)
  })

  it('has no key for the browser', () => {
    const address = 'https://tiles.example.org/{z}/{x}/{y}.png?key={secret}'
    expect(tileTemplateError(address, false)).toBe('secret_requires_proxy')
    expect(tileTemplateError(address.replace('https', 'http'), false)).toBe('proxy_required')
    expect(translateTileTemplate(address.replace('{secret}', '%7Bsecret%7D')).template).toBe(address)
  })

  it('limits the length and ignores surrounding spaces', () => {
    const address = 'https://tiles.example.org/{z}/{x}/{y}.png'
    expect(tileTemplateError(` ${address} `, false)).toBeNull()
    const fits = `${address}?${'🗺'.repeat(2048 - address.length - 1)}`
    expect(tileTemplateError(` ${fits} `, false)).toBeNull()
    expect(tileTemplateError(`${fits}a`, false)).toBe('url_template_too_long')
  })

  it('leaves the stored address and an empty field alone', () => {
    const older = 'https://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png'
    const direct = (address: string) => ({ url_template: address, proxy_through_backend: false })
    expect(changedTileTemplateError(direct(older), direct(older))).toBeNull()
    expect(changedTileTemplateError(direct(older), direct('https://tiles.example.org/{z}/{x}/{y}.png'))).toBe(
      'multiple_switches',
    )
    expect(changedTileTemplateError(direct(' '), undefined)).toBeNull()
  })

  describe('with a choice of who loads the tiles', () => {
    const plain = 'http://maps.example.org/{z}/{x}/{y}.png'

    it('accepts http only when the Skadia server loads them', () => {
      expect(tileTemplateError(plain, false)).toBe('proxy_required')
      expect(tileTemplateError(plain, true)).toBeNull()
      expect(tileTemplateError('http://user@maps.example.org/{z}/{x}/{y}.png', true)).toBe('credentials_in_url')
      expect(tileTemplateError('http://ma ps.example.org/{z}/{x}/{y}.png', true)).toBe('invalid_url')
      expect(tileTemplateError('ftp://maps.example.org/{z}/{x}/{y}.png', true)).toBe('invalid_url')
    })

    it('checks the stored address again when the choice changes', () => {
      const proxied = { url_template: plain, proxy_through_backend: true }
      const direct = { url_template: plain, proxy_through_backend: false }
      expect(changedTileTemplateError(proxied, proxied)).toBeNull()
      expect(changedTileTemplateError(direct, proxied)).toBe('proxy_required')
      expect(changedTileTemplateError(direct, direct)).toBeNull()
      expect(changedTileTemplateError(proxied, direct)).toBeNull()
    })
  })

  it('accepts an address that is translated when the field is left', () => {
    expect(
      changedTileTemplateError(
        { url_template: 'https://tiles.example.org/{zoom}/{x}/{y}.png', proxy_through_backend: false },
        undefined,
      ),
    ).toBeNull()
  })
})

describe('fillTileTemplate', () => {
  const tiles = cases.valid.flatMap(({ name, template, tiles }) => tiles.map(tile => ({ name, template, ...tile })))
  it.each(tiles)('fills $name at $z/$x/$y', ({ template, url, ...tile }) => {
    expect(fillTileTemplate(template, tile, 256)).toBe(url)
  })

  it('asks a map service for the size of the image', () => {
    const template = 'https://maps.example.org/wms?bbox={bbox-epsg-3857}&width={width}&height={height}'
    expect(fillTileTemplate(template, { z: 0, x: 0, y: 0 }, 512)).toMatch(/&width=512&height=512$/)
  })

  it.each(['{r}', '{Y}', '{unknown}', '{constructor}'])('returns null for %s', placeholder => {
    expect(fillTileTemplate(`https://t.example.org/{z}/{x}/${placeholder}`, { z: 3, x: 4, y: 2 }, 256)).toBeNull()
  })
})

describe('mapTileAddresses', () => {
  it('turns a row counted from the bottom into the row order of the source', () => {
    expect(mapTileAddresses('https://{switch:a,b}.example.org/{z}/{x}/{-y}.png', 256)).toEqual({
      tiles: ['https://a.example.org/{z}/{x}/{y}.png', 'https://b.example.org/{z}/{x}/{y}.png'],
      scheme: 'tms',
    })
  })

  it('fills the size and leaves the other placeholders to the map', () => {
    const template = 'https://maps.example.org/wms?bbox={bbox-epsg-3857}&width={width}&height={height}&{ratio}'
    expect(mapTileAddresses(template, 512)).toEqual({
      tiles: ['https://maps.example.org/wms?bbox={bbox-epsg-3857}&width=512&height=512&{ratio}'],
      scheme: 'xyz',
    })
  })
})

describe('translateTileTemplate', () => {
  it.each([
    ['tms:https://tiles.example.org/{zoom}/{x}/{-y}.png', { template: 'https://tiles.example.org/{z}/{x}/{-y}.png' }],
    [
      'tms[18]:https://tiles.example.org/{zoom}/{x}/{y}.png',
      { template: 'https://tiles.example.org/{z}/{x}/{y}.png', maxZoom: 18 },
    ],
    [
      'TMS[3,18]:https://{switch:a,b}.example.org/{zoom}/{x}/{y}.png',
      { template: 'https://{switch:a,b}.example.org/{z}/{x}/{y}.png', minZoom: 3, maxZoom: 18 },
    ],
    [
      ' wms:https://maps.example.org/wms?SRS={proj}&WIDTH={width}&HEIGHT={height}&BBOX={bbox}',
      {
        template: 'https://maps.example.org/wms?SRS=EPSG:3857&WIDTH={width}&HEIGHT={height}&BBOX={bbox-epsg-3857}',
      },
    ],
    [
      'https://maps.example.org/export?bboxSR={wkid}&bbox={bbox}',
      { template: 'https://maps.example.org/export?bboxSR=3857&bbox={bbox-epsg-3857}' },
    ],
    [
      'https://maps.example.org/wms?SRS={proj}&BBOX={w},{s},{e},{n}',
      { template: 'https://maps.example.org/wms?SRS=EPSG:3857&BBOX={bbox-epsg-3857}' },
    ],
    [
      'tms[3-18]:https://tiles.example.org/%7Bz%7D/%7bx%7d/%7B-y%7D{r}.png',
      { template: 'https://tiles.example.org/{z}/{x}/{-y}{ratio}.png', minZoom: 3, maxZoom: 18 },
    ],
    // Brackets of the address itself stay as they are.
    [
      'https://%7Bswitch:a,b%7D.example.org/%7Bz%7D/{x}/{y}.png?item=%7B1a2b3c4d-0000-1111%7D',
      { template: 'https://{switch:a,b}.example.org/{z}/{x}/{y}.png?item=%7B1a2b3c4d-0000-1111%7D' },
    ],
    // Limits a layer cannot have.
    [
      'tms[0,30]:https://tiles.example.org/{z}/{x}/{y}.png',
      { template: 'https://tiles.example.org/{z}/{x}/{y}.png', minZoom: 0, maxZoom: 24 },
    ],
    ['tms[18,3]:https://tiles.example.org/{z}/{x}/{y}.png', { template: 'https://tiles.example.org/{z}/{x}/{y}.png' }],
  ])('translates %s', (address, expected) => {
    const result = translateTileTemplate(address)
    expect(result).toEqual(expected)
    expect(tileTemplateError(result.template, false)).toBeNull()
  })

  it.each([...cases.valid.map(({ template }) => template), 'tms:', 'https://{s}.example.org/{z}/{x}/{y}.png'])(
    'leaves %s as it is',
    address => {
      expect(translateTileTemplate(address)).toEqual({ template: address })
    },
  )
})

describe('tile zoom range', () => {
  const quadkey = 'https://tiles.example.org/{quadkey}.png'
  it.each([null, 0])('does not exceed maximum zero with minimum %s', min => {
    expect(hasTileZoomRange(quadkey, min, 0)).toBe(false)
    expect(clampTileZoom(5, quadkey, min, 0)).toBeNull()
    expect(clampTileZoom(0, quadkey, min, 1)).toBe(1)
  })

  it('preserves defaults, equal limits and ordinary zoom zero', () => {
    expect(clampTileZoom(5, quadkey, 3, 3)).toBe(3)
    expect(clampTileZoom(0, quadkey, null, null)).toBe(1)
    expect(clampTileZoom(30, quadkey, null, null)).toBe(22)
    expect(clampTileZoom(5, 'https://tiles.example.org/{z}/{x}/{y}', 0, 0)).toBe(0)
  })

  it('uses only transmitted addressing for rendering decisions', () => {
    const grid = 'https://tiles.example.org/{z}/{x}/{y}.png'
    expect(lowestTileZoom(`${grid}#{quadkey}`, 0)).toBe(0)
    expect(usesTileExtent(`${grid}#{bbox-epsg-3857}`)).toBe(false)
    expect(mapTileAddresses(`${grid}#{-y}`, 256).scheme).toBe('xyz')
  })
})
