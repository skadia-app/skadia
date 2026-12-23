import { describe, expect, it } from 'vitest'
import type { MapLayerRole } from '@/api/mapLayers'
import { wms111, wms130 } from '@/test/wmsService'
import { parseMapService } from './mapService'
import { tileTemplateError } from './tileTemplate'
import type { MapService } from './serviceCapabilities'

const ENTERED = 'https://maps.example.org/wms'

function read(xml: string, entered = ENTERED): MapService {
  const result = parseMapService(xml, entered)
  if (!('service' in result)) throw new Error(result.problem.kind)
  return result.service
}

/** A service whose outermost layer offers the projection of the map. */
const service = (layers: string, parts: Partial<Parameters<typeof wms130>[0]> = {}, entered?: string) =>
  read(wms130({ ...parts, layers: `<Layer><Title>All</Title><CRS>EPSG:3857</CRS>${layers}</Layer>` }), entered)

const plain = (name: string, content = '', attributes = '') =>
  `<Layer ${attributes}><Name>${name}</Name><Title>Title of ${name}</Title>${content}</Layer>`

function combine(from: MapService, names: string[], wanted?: MapLayerRole) {
  const chosen = names.map(entry => {
    const [name, style = ''] = entry.split('@')
    return { layer: from.layers.findIndex(layer => layer.name === name), style }
  })
  const suggested = chosen.some(({ layer }) => from.layers[layer].opaque) ? 'base' : 'overlay'
  return from.form(chosen, wanted ?? suggested)
}

function choose(from: MapService, ...names: string[]) {
  const form = combine(from, names)
  if (form === null) throw new Error('no form')
  return form
}

const parameters = (address: string) => Object.fromEntries(new URL(address).searchParams)

describe('layers of a map service', () => {
  it('reads version 1.3.0 with what groups pass on', () => {
    const [first, second] = service(`
      <Layer opaque="1"><Title>Terrain</Title>
        <EX_GeographicBoundingBox>
          <westBoundLongitude>8.12341</westBoundLongitude><eastBoundLongitude>12.5</eastBoundLongitude>
          <southBoundLatitude>46</southBoundLatitude><northBoundLatitude>48.98765</northBoundLatitude>
        </EX_GeographicBoundingBox>
        <Attribution><Title>Survey</Title></Attribution>
        <Style><Name>grey</Name><Title>Grey</Title></Style>
        ${plain('relief')}
        ${plain('slope', '<CRS>EPSG:25832</CRS><Style><Name>steep</Name></Style><Attribution><Title>Others</Title></Attribution>', 'opaque="0"')}
      </Layer>`).layers
    expect(first).toEqual({
      name: 'relief',
      title: 'Title of relief',
      groups: ['Terrain'],
      isGroup: false,
      styles: [{ name: 'grey', title: 'Grey' }],
      opaque: true,
      projections: ['EPSG:3857'],
      area: [8.1234, 46, 12.5, 48.9877],
      minZoom: 0,
      maxZoom: 22,
      credit: { title: 'Survey', url: null },
      times: null,
      problem: null,
    })
    expect(second).toMatchObject({
      name: 'slope',
      styles: [
        { name: 'grey', title: 'Grey' },
        { name: 'steep', title: 'steep' },
      ],
      opaque: false,
      credit: { title: 'Others' },
    })
  })

  it('reads version 1.1.1', () => {
    const old = read(
      wms111({
        layers: `<Layer><Title>All</Title><SRS>EPSG:4326 EPSG:900913</SRS>
          <LatLonBoundingBox minx="10" miny="46" maxx="12" maxy="48"/>${plain('paths', '<ScaleHint min="0" max="864.5"/>')}</Layer>`,
      }),
    )
    // A diagonal of 864.5 m is a pixel of 611.3 m, just below that of zoom 7 with 512 pixels (611.5 m).
    expect(old.layers).toMatchObject([
      { name: 'paths', projections: ['EPSG:900913'], area: [10, 46, 12, 48], minZoom: 8, maxZoom: 22 },
    ])
    expect(parameters(choose(old, 'paths').url_template)).toMatchObject({ VERSION: '1.1.1', SRS: 'EPSG:900913' })
  })

  it('keeps layers visible that cannot be used and says why', () => {
    const layers = read(
      wms130({
        layers: `<Layer><Title>All</Title><CRS>CRS:84</CRS>${plain('elsewhere')}
          ${plain('narrow', '<CRS>EPSG:3857</CRS><MinScaleDenominator>5000</MinScaleDenominator><MaxScaleDenominator>5100</MaxScaleDenominator>')}
          ${plain('fine', '<CRS>EPSG:3857</CRS>')}</Layer>`,
      }),
    ).layers
    expect(layers.map(layer => layer.problem)).toEqual(['projection', 'scale', null])
    expect(service(plain('drawing'), { formats: ['image/svg+xml'] }).layers[0].problem).toBe('format')
    for (const attributes of ['noSubsets="1"', 'fixedWidth="800"', 'fixedHeight="600"']) {
      expect(service(plain('whole', '', attributes)).layers[0].problem).toBe('size')
    }
    expect(service(plain('a', '', 'noSubsets="0" fixedWidth="0"')).layers[0].problem).toBeNull()
    const inGroup = (own: string) => service(`<Layer fixedWidth="800">${plain('a', '', own)}</Layer>`).layers[0].problem
    expect(inGroup('noSubsets="0"')).toBe('size')
    expect(inGroup('fixedWidth="0"')).toBeNull()
    expect(service(plain('a'), { service: '<MaxHeight>200</MaxHeight>' }).layers[0].problem).toBe('size')
  })

  it.each([
    // The scale of zoom 10 with 512 pixels is 1:272,989.
    ['<MaxScaleDenominator>272990</MaxScaleDenominator>', 10, 22],
    ['<MaxScaleDenominator>272989.3867</MaxScaleDenominator>', 10, 22],
    ['<MaxScaleDenominator>272000</MaxScaleDenominator>', 11, 22],
    ['<MinScaleDenominator>272989.3867</MinScaleDenominator>', 0, 10],
    ['<MinScaleDenominator>273500</MinScaleDenominator>', 0, 9],
    ['<MinScaleDenominator>0</MinScaleDenominator><MaxScaleDenominator>x</MaxScaleDenominator>', 0, 22],
  ])('turns %s into zoom levels %i to %i', (limits, minZoom, maxZoom) => {
    expect(service(plain('a', limits)).layers[0]).toMatchObject({ minZoom, maxZoom, problem: null })
  })

  it.each([
    ['the whole world', [-180, -90, 180, 90]],
    ['an area across the date line', [170, -20, -170, 20]],
    ['degrees up to 360', [0, -20, 360, 20]],
    ['a point', [0, 0, 0, 0]],
    ['no numbers', ['', 1, 2, 3]],
  ])('sets no limits for %s', (_, [west, south, east, north]) => {
    const box = `<EX_GeographicBoundingBox><westBoundLongitude>${west}</westBoundLongitude><eastBoundLongitude>${east}</eastBoundLongitude><southBoundLatitude>${south}</southBoundLatitude><northBoundLatitude>${north}</northBoundLatitude></EX_GeographicBoundingBox>`
    expect(choose(service(plain('a', box)), 'a')).toMatchObject({ bounds_west: '', bounds_north: '' })
  })

  it('marks groups that can be requested', () => {
    const nested = `<Layer><Name>all</Name><Title>Everything</Title>${plain('one')}</Layer>`
    expect(service(nested).layers).toMatchObject([
      { name: 'all', isGroup: true, groups: [] },
      { name: 'one', isGroup: false, groups: ['Everything'] },
    ])
  })

  it('lists a style that a layer repeats only once, also with very many', () => {
    const style = (name: string, title: string) => `<Style><Name>${name}</Name><Title>${title}</Title></Style>`
    const inherited = Array.from({ length: 5000 }, (_, i) => style(`s${i}`, 'From the group')).join('')
    const [layer] = service(`<Layer>${inherited}${plain('a', style('s1', 'Own'))}</Layer>`).layers
    expect(layer.styles).toHaveLength(5000)
    expect(layer.styles[1]).toEqual({ name: 's1', title: 'Own' })
  })

  it('keeps names as they are and shortens texts to show', () => {
    const [layer] = service(
      `<Layer><Name>\n Roads  A\u00a0B </Name><Title>Roads  of\n${'x'.repeat(5000)}</Title></Layer>`,
    ).layers
    expect(layer.name).toBe('Roads  A\u00a0B')
    expect(layer.title).toMatch(/^Roads of x+…$/)
    expect(layer.title).toHaveLength(2001)
  })

  it.each(['1.3.0&amp;SLD=https://a.example', '1.3', '2.0.0'])('does not read version %s', version => {
    const xml = wms130({ layers: plain('a') }).replace('version="1.3.0"', `version="${version}"`)
    expect(parseMapService(xml, ENTERED)).toEqual({ problem: { kind: 'no_service' } })
  })

  it('takes terms as text and leaves out the keyword for none', () => {
    const terms = '<Fees>none</Fees><AccessConstraints>See &lt;b&gt;our\n  page&lt;/b&gt;</AccessConstraints>'
    expect(service(plain('a'), { service: terms })).toMatchObject({
      fees: null,
      accessConstraints: 'See <b>our page</b>',
    })
  })
})

describe('form fields for chosen layers', () => {
  it('asks for a transparent image of one layer', () => {
    const form = choose(service(plain('nature:reserves &amp; parks')), 'nature:reserves & parks')
    expect(form).toMatchObject({
      name: 'Title of nature:reserves & parks',
      role: 'overlay',
      tile_size: 512,
      attribution: 'Karten von Beispielland',
      bounds_west: '',
      min_zoom: '0',
      max_zoom: '22',
    })
    expect(form.url_template).toBe(
      'https://maps.example.org/wms?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=nature:reserves%20%26%20parks&STYLES=' +
        '&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE',
    )
    expect(tileTemplateError(form.url_template, false)).toBeNull()
  })

  it('makes an opaque layer a base map of photos', () => {
    const form = choose(service(plain('aerial', '', 'opaque="true"')), 'aerial')
    expect(form.role).toBe('base')
    expect(parameters(form.url_template)).toMatchObject({ FORMAT: 'image/jpeg', TRANSPARENT: 'FALSE' })
  })

  it('requests an image for the way the map is used', () => {
    const from = service(plain('aerial'))
    const base = combine(from, ['aerial'], 'base')
    expect(base?.role).toBe('base')
    expect(parameters(base?.url_template ?? '')).toMatchObject({ FORMAT: 'image/jpeg', TRANSPARENT: 'FALSE' })
    const onlyPng = service(plain('aerial'), { formats: ['image/png'] })
    expect(parameters(combine(onlyPng, ['aerial'], 'base')?.url_template ?? '')).toMatchObject({ FORMAT: 'image/png' })
  })

  it('takes a service without transparent images as a base map', () => {
    const from = service(plain('a'), { formats: ['image/jpeg'] })
    expect(from.layers[0]).toMatchObject({ opaque: true, problem: null })
  })

  it('combines layers with one style entry each', () => {
    const area = (west: number, east: number) =>
      `<EX_GeographicBoundingBox><westBoundLongitude>${west}</westBoundLongitude><eastBoundLongitude>${east}</eastBoundLongitude><southBoundLatitude>46</southBoundLatitude><northBoundLatitude>47</northBoundLatitude></EX_GeographicBoundingBox>`
    const both = service(
      plain('low', `${area(8, 9)}<MaxScaleDenominator>272990</MaxScaleDenominator><Style><Name>a,b</Name></Style>`) +
        plain('high', `${area(10, 11)}<MaxScaleDenominator>1000000</MaxScaleDenominator>`) +
        plain('everywhere'),
    )
    const form = choose(both, 'low', 'high')
    expect(parameters(form.url_template)).toMatchObject({ LAYERS: 'low,high', STYLES: ',' })
    expect(parameters(choose(both, 'high', 'low@dotted').url_template)).toMatchObject({
      LAYERS: 'high,low',
      STYLES: ',dotted',
    })
    expect(form).toMatchObject({
      name: 'Title of low, Title of high',
      bounds_west: '8',
      bounds_east: '11',
      min_zoom: '9',
    })
    expect(choose(both, 'low', 'everywhere').bounds_west).toBe('')
  })

  it('uses a projection that all chosen layers have', () => {
    const mixed = read(
      wms130({
        layers: `<Layer><Title>All</Title>${plain('a', '<CRS>EPSG:3857</CRS><CRS>EPSG:900913</CRS>')}${plain('b', '<CRS>EPSG:900913</CRS>')}</Layer>`,
      }),
    )
    expect(parameters(choose(mixed, 'a').url_template).CRS).toBe('EPSG:3857')
    expect(parameters(choose(mixed, 'a', 'b').url_template).CRS).toBe('EPSG:900913')
    const apart = read(
      wms130({
        layers: `<Layer><Title>All</Title>${plain('a', '<CRS>EPSG:3857</CRS>')}${plain('b', '<CRS>EPSG:900913</CRS>')}</Layer>`,
      }),
    )
    expect(combine(apart, ['a', 'b'])).toBeNull()
  })

  it('asks for smaller tiles when the service limits the size', () => {
    const small = service(plain('a', '<MaxScaleDenominator>272990</MaxScaleDenominator>'), {
      service: '<LayerLimit>2</LayerLimit><MaxWidth>400</MaxWidth>',
    })
    expect(small.layerLimit).toBe(2)
    expect(choose(small, 'a')).toMatchObject({ tile_size: 256, min_zoom: '11' })
  })

  it('names and links the sources without taking over markup', () => {
    const credit = (title: string, url: string) =>
      `<Attribution><Title>${title}</Title><OnlineResource xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="${url}"/></Attribution>`
    const sources = service(
      plain('a', credit('A &lt;img src=x&gt;', 'https://a.example/?x=&quot;1&amp;y=2')) +
        plain('b', credit('B', 'javascript:alert(1)')) +
        plain('c', credit('B', 'https://b.example')) +
        plain('long', credit('&amp;'.repeat(600), 'https://b.example')),
    )
    const linked = '<a href="https://a.example/?x=&quot;1&amp;y=2">A &lt;img src=x&gt;</a>'
    expect(choose(sources, 'a', 'b').attribution).toBe(`${linked}, B`)
    for (const twice of [
      ['a', 'b', 'c'],
      ['a', 'c', 'b'],
    ]) {
      expect(choose(sources, ...twice).attribution).toBe(`${linked}, <a href="https://b.example">B</a>`)
    }
    const { attribution } = choose(sources, 'long')
    expect(attribution).toMatch(/^(?:&amp;)+…$/)
    expect(attribution.length).toBeLessThanOrEqual(500)
  })

  it('leaves room for what the API adds to links', () => {
    const linked = (length: number) => {
      const credit = `<Attribution><Title>${'x'.repeat(length)}</Title><OnlineResource xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="https://a.example"/></Attribution>`
      return choose(service(plain('a', credit)), 'a').attribution
    }
    const markup = '<a href="https://a.example"></a>'.length + ' rel="nofollow"'.length
    expect(linked(500 - markup)).toContain('<a ')
    expect(linked(501 - markup)).toBe('x'.repeat(501 - markup))
  })

  it('shortens a long name', () => {
    expect(choose(service(plain('x'.repeat(300))), 'x'.repeat(300)).name).toHaveLength(200)
  })

  it.each([
    ['nothing', undefined, 'https://maps.example.org/wms?map=a%2Fb&Key=k&SERVICE=WMS&'],
    [
      'http and own parameters',
      'http://maps.example.org/images?map=c&amp;service=WMS&amp;styles=x&amp;',
      'https://maps.example.org/images?map=c&Key=k&SERVICE=WMS&',
    ],
    ['another server', 'https://images.example.net/ows?', 'https://images.example.net/ows?SERVICE=WMS&'],
    ['a relative address', '/images', 'https://maps.example.org/images?map=a%2Fb&Key=k&SERVICE=WMS&'],
    ['no web address', 'ftp://maps.example.org/', 'https://maps.example.org/wms?map=a%2Fb&Key=k&SERVICE=WMS&'],
    ['brackets', 'https://images.example.net/{a}?a={b}', 'https://images.example.net/%7Ba%7D?a=%7Bb%7D&SERVICE=WMS&'],
  ])('requests images where the service says: %s', (_, images, start) => {
    const from = service(
      plain('a'),
      { images },
      'https://maps.example.org/wms?map=a%2Fb&Key=k&Request=GetCapabilities&VERSION=1.3.0&layers=x',
    )
    const { url_template } = choose(from, 'a')
    expect(url_template.slice(0, start.length)).toBe(start)
    expect(url_template.match(/service=/gi)).toHaveLength(1)
    expect(tileTemplateError(url_template, false)).toBeNull()
  })
})

describe('a map service with times', () => {
  const listed = '2031-05-01T00:00:00Z/2031-05-01T02:00:00Z/PT5M'

  it('reads the times of both versions, also those of a group', () => {
    const current = service(
      `<Layer><Title>Radar</Title><Dimension name="elevation">0</Dimension><Dimension name="time" default="x"> ${listed} </Dimension>${plain('rain')}</Layer>${plain('relief')}`,
    )
    expect(current.layers.map(({ times }) => times)).toEqual([listed, null])
    const older = read(
      wms111({
        layers: `<Layer><Title>All</Title><SRS>EPSG:3857</SRS>${plain('rain', `<Dimension name="time" units="ISO8601"/><Extent name="TIME">${listed}</Extent>`)}</Layer>`,
      }),
    )
    expect(older.layers[0].times).toBe(listed)
  })

  it('leaves the choice of a time to overlays', () => {
    const from = service(`${plain('relief')}${plain('rain', `<Dimension name="time">${listed}</Dimension>`)}`)
    const overlay = combine(from, ['relief', 'rain'], 'overlay')!.url_template
    expect(overlay).toMatch(/&TIME=\{time\}$/)
    expect(tileTemplateError(overlay, false)).toBeNull()
    expect(combine(from, ['rain'], 'base')!.url_template).not.toContain('TIME')
    expect(combine(from, ['relief'], 'overlay')!.url_template).not.toContain('TIME')
  })
})
