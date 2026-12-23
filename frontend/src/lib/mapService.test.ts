import { afterEach, describe, expect, it, vi } from 'vitest'
import { wms130 } from '@/test/wmsService'
import { tileGrid, tileLayer, wmts } from '@/test/wmtsService'
import { decodeXml, loadMapService, parseMapService } from './mapService'

const WMS = wms130({ layers: '<Layer><Name>a</Name><Title>Höhen</Title><CRS>EPSG:3857</CRS></Layer>' })

function answer(body: BodyInit | null, init?: ResponseInit) {
  const request = vi.fn((_url: string, _options: RequestInit) => Promise.resolve(new Response(body, init)))
  vi.stubGlobal('fetch', request)
  return request
}

const load = (address = 'https://maps.example.org/wms') => loadMapService(address, new AbortController().signal)

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('loadMapService', () => {
  it.each([
    ['https://maps.example.org/wms', 'https://maps.example.org/wms?SERVICE=WMS&REQUEST=GetCapabilities'],
    [
      ' http://maps.example.org/wms?map=x&service=wms&version=1.1.1&request=GetMap&layers=a&bbox={bbox-epsg-3857}#top ',
      'https://maps.example.org/wms?map=x&SERVICE=WMS&VERSION=1.1.1&REQUEST=GetCapabilities',
    ],
    ['wms:https://maps.example.org/', 'https://maps.example.org/?SERVICE=WMS&REQUEST=GetCapabilities'],
  ])('asks %s without cookies', async (entered, url) => {
    const request = answer(WMS)
    expect(await load(entered)).toMatchObject({ service: { layers: [{ title: 'Höhen' }] } })
    expect(request).toHaveBeenCalledWith(url, expect.objectContaining({ mode: 'cors', credentials: 'omit' }))
  })

  it.each(['maps', 'ftp://maps.example.org', 'https://user:pass@maps.example.org/wms', 'https://'])(
    'does not ask %s',
    async entered => {
      const request = answer(WMS)
      expect(await load(entered)).toEqual({ problem: { kind: 'invalid_address' } })
      expect(request).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['https://maps.example.org/ows', ['?SERVICE=WMS&REQUEST=GetCapabilities', '?SERVICE=WMTS&REQUEST=GetCapabilities']],
    [
      'https://maps.example.org/wmts?a=b',
      ['?a=b&SERVICE=WMTS&REQUEST=GetCapabilities', '?a=b&SERVICE=WMS&REQUEST=GetCapabilities'],
    ],
    ['https://maps.example.org/wmts?Service=wms', ['?SERVICE=WMS&REQUEST=GetCapabilities']],
    [
      'https://maps.example.org/ows?service=WMTS&version=1.0.0&layer=a&tilematrix=1',
      ['?SERVICE=WMTS&REQUEST=GetCapabilities'],
    ],
    ['http://maps.example.org/1.0.0/WMTSCapabilities.xml?version=2', ['?version=2']],
  ])('looks for the kinds of service that %s can be', async (entered, queries) => {
    const request = answer('nothing')
    expect(await load(entered)).toEqual({ problem: { kind: 'no_service' } })
    expect(request.mock.calls.map(([url]) => new URL(url).search)).toEqual(queries)
  })

  it('finds a tile service behind the first refusal', async () => {
    const tiles = wmts(tileLayer() + tileGrid())
    const request = vi.fn((url: string) => {
      if (url.includes('=WMTS')) return Promise.resolve(new Response(tiles))
      return Promise.reject(new TypeError('Failed to fetch'))
    })
    vi.stubGlobal('fetch', request)
    expect(await load('https://maps.example.org/ows')).toMatchObject({ service: { layers: [{ title: 'Karte topo' }] } })
    expect(request).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['the status', [404, 'nothing'], { kind: 'refused', status: 404 }],
    [
      'the words of the service',
      ['nothing', '<ExceptionReport>Later</ExceptionReport>'],
      { kind: 'service_error', message: 'Later' },
    ],
    [
      'the words of the service before the status',
      ['<ServiceExceptionReport>Locked</ServiceExceptionReport>', 400],
      { kind: 'service_error', message: 'Locked' },
    ],
    ['that there is no access', [null, 'nothing'], { kind: 'unreachable' }],
    ['that the answer is too large', ['nothing', 'large'], { kind: 'too_large' }],
  ])('names %s when neither kind of service answers', async (_, answers, expected) => {
    const left = [...answers]
    vi.stubGlobal('fetch', () => {
      const next = left.shift()
      if (next === null) return Promise.reject(new TypeError('Failed to fetch'))
      if (next === 'large') return Promise.resolve(new Response('x', { headers: { 'content-length': '10485761' } }))
      return Promise.resolve(typeof next === 'number' ? new Response('no', { status: next }) : new Response(next))
    })
    expect(await load('https://maps.example.org/ows')).toEqual({ problem: expected })
    expect(left).toEqual([])
  })

  it('stops between the two requests', async () => {
    const controller = new AbortController()
    const request = vi.fn(() => {
      controller.abort()
      return Promise.resolve(new Response('nothing'))
    })
    vi.stubGlobal('fetch', request)
    expect(await loadMapService('https://maps.example.org/ows', controller.signal)).toBeNull()
    expect(request).toHaveBeenCalledTimes(1)
  })

  it('names the status of a refused request', async () => {
    answer('no', { status: 403 })
    expect(await load()).toEqual({ problem: { kind: 'refused', status: 403 } })
  })

  it('passes on the reason for a refusal, shortened', async () => {
    const reason = `<ServiceExceptionReport><ServiceException>Broken ${'x'.repeat(1000)}</ServiceException></ServiceExceptionReport>`
    answer(reason, { status: 500 })
    const result = await load()
    expect(result).toMatchObject({
      problem: { kind: 'service_error', message: expect.stringMatching(/^Broken x{293}…$/) },
    })
  })

  it('stops reading an answer that is too large', async () => {
    answer(null, { headers: {} })
    const piece = new Uint8Array(6 * 1024 * 1024)
    const cancel = vi.fn()
    let sent = 0
    const endless = new ReadableStream({
      pull(controller) {
        sent++
        controller.enqueue(piece)
      },
      cancel,
    })
    answer(endless)
    expect(await load()).toEqual({ problem: { kind: 'too_large' } })
    expect(cancel).toHaveBeenCalled()
    expect(sent).toBeLessThan(5)

    const request = answer('short', { headers: { 'content-length': '10485761' } })
    expect(await load('https://maps.example.org/ows')).toEqual({ problem: { kind: 'too_large' } })
    expect(request).toHaveBeenCalledTimes(1)
  })

  it('tells no access from no answer in time', async () => {
    vi.stubGlobal('fetch', () => Promise.reject(new TypeError('Failed to fetch')))
    expect(await load()).toEqual({ problem: { kind: 'unreachable' } })

    const timeout = vi
      .spyOn(AbortSignal, 'timeout')
      .mockImplementation(() => AbortSignal.abort(new DOMException('late', 'TimeoutError')))
    expect(await load('https://maps.example.org/ows')).toEqual({ problem: { kind: 'timeout' } })
    // One limit for both requests.
    expect(timeout.mock.calls).toEqual([[60_000]])
  })

  it('has no result once it is stopped', async () => {
    const controller = new AbortController()
    vi.stubGlobal('fetch', () => {
      controller.abort()
      return Promise.reject(new DOMException('stopped', 'AbortError'))
    })
    expect(await loadMapService('https://maps.example.org/wms', controller.signal)).toBeNull()
  })
})

describe('parseMapService', () => {
  const kind = (xml: string) => {
    const result = parseMapService(xml, 'https://maps.example.org/wms')
    return 'problem' in result ? result.problem : null
  }

  it('does not take other documents for a service', () => {
    for (const document of [
      '<!doctype html><html><body><p>Sign in<br></body></html>',
      '<html xmlns="http://www.w3.org/1999/xhtml"/>',
      '',
      '{"error":1}',
      WMS.slice(0, 200),
      WMS.replace('version="1.3.0" ', 'version="1.0.0" '),
    ]) {
      expect(kind(document)).toEqual({ kind: 'no_service' })
    }
    expect(kind(wms130({ layers: '<Layer><Title>Empty</Title></Layer>' }))).toEqual({ kind: 'no_layers' })
    expect(kind(`\n${WMS}`)).toBeNull()
  })

  it('passes on what the service complains about', () => {
    expect(
      kind(
        '<ServiceExceptionReport><ServiceException code="x">\n Map file\n missing </ServiceException></ServiceExceptionReport>',
      ),
    ).toEqual({ kind: 'service_error', message: 'Map file missing' })
  })
})

describe('decodeXml', () => {
  const latin = Uint8Array.from('<?xml version="1.0" encoding="ISO-8859-1"?><a>Höhe</a>', c => c.charCodeAt(0))

  it('uses the character set that the answer or the document names', () => {
    expect(decodeXml(latin, 'text/xml')).toContain('Höhe')
    expect(decodeXml(latin.subarray(43), 'text/xml; charset="iso-8859-1"')).toBe('<a>Höhe</a>')
    expect(decodeXml(new TextEncoder().encode('<a>Höhe</a>'), null)).toBe('<a>Höhe</a>')
    const utf16 = new Uint8Array(2 * '\ufeff<a>Höhe</a>'.length)
    for (const [i, code] of [...'\ufeff<a>Höhe</a>'].entries()) {
      utf16[2 * i] = code.charCodeAt(0) & 255
      utf16[2 * i + 1] = code.charCodeAt(0) >> 8
    }
    expect(decodeXml(utf16, 'text/xml')).toBe('<a>Höhe</a>')
    expect(decodeXml(new TextEncoder().encode('<a>Höhe</a>'), 'text/xml; charset=unknown')).toBe('<a>Höhe</a>')
  })
})
