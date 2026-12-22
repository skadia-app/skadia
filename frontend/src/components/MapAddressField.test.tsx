import { useState } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { clearToken, setToken } from '@/lib/auth'
import type { StoredViewport } from '@/lib/mapViewport'
import { emptyLayerForm, type MapLayerForm } from '@/lib/mapLayerForm'
import MapAddressField, { ADDRESS_ERROR_DELAY_MS } from './MapAddressField'

const viewportMock = vi.hoisted(() => ({ load: vi.fn(), ready: vi.fn(), userId: 'preview-account' }))
vi.mock('@/lib/mapViewport', async importOriginal => {
  const original = await importOriginal<typeof import('@/lib/mapViewport')>()
  return { ...original, lastCamera: () => viewportMock.load() ?? original.lastCamera() }
})

vi.mock('@/hooks/useAccountMapViewport', () => ({ useAccountMapViewport: viewportMock.ready }))
vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useCurrentUserId: () => viewportMock.userId,
}))

const TILES = 'https://tiles.example.org/{z}/{x}/{y}.png'

const PROXIED_TILES = `${window.location.origin}/api/v1/map-layers/7/tiles/{z}/{x}/{y}?tv=abc`

interface FormProps {
  address?: string
  stored?: string
  min?: string
  max?: string
  tiles?: Partial<MapLayerForm>
  /** Given for a form that offers to load the tiles through the Skadia server. */
  proxied?: boolean
  storedProxied?: boolean
  proxiedTiles?: string | null
}

function Form({
  address = '',
  stored,
  min = '0',
  max = '22',
  tiles,
  proxied = false,
  storedProxied = false,
  proxiedTiles,
}: FormProps) {
  const [form, setForm] = useState({
    ...emptyLayerForm('base'),
    url_template: address,
    min_zoom: min,
    max_zoom: max,
    ...tiles,
  })
  return (
    <>
      <MapAddressField
        id="address"
        label="Adresse"
        form={{ ...form, proxy_through_backend: proxied }}
        stored={stored === undefined ? null : { ...form, url_template: stored, proxy_through_backend: storedProxied }}
        proxiedTiles={proxiedTiles}
        onChange={update => setForm(previous => ({ ...previous, ...update }))}
      />
      <output>{`${form.min_zoom}-${form.max_zoom}`}</output>
    </>
  )
}

const field = () => screen.getByLabelText('Adresse')
const type = (value: string) => fireEvent.input(field(), { target: { value }, inputType: 'insertText' })
const paste = (value: string) => fireEvent.input(field(), { target: { value }, inputType: 'insertFromPaste' })
const testButton = () => screen.getByRole('button', { name: 'Adresse testen' })

describe('MapAddressField', () => {
  const fetchMock = vi.fn()
  const decodeMock = vi.fn()

  beforeEach(() => {
    viewportMock.load.mockReset().mockReturnValue(null)
    viewportMock.ready.mockReset().mockReturnValue(true)
    decodeMock.mockReset().mockResolvedValue({ close: vi.fn() })
    vi.stubGlobal('createImageBitmap', decodeMock)
    fetchMock.mockReset()
    vi.stubGlobal('fetch', fetchMock)
    URL.createObjectURL = vi.fn(() => 'blob:tile')
    URL.revokeObjectURL = vi.fn()
  })
  afterEach(() => vi.unstubAllGlobals())

  it('explains the provider request without sending one before the test is requested', () => {
    render(<Form address={TILES} />)
    expect(screen.getByText(/Dabei erhält der Anbieter die Koordinaten der Kachel/)).toBeVisible()
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('translates a pasted address and takes over its zoom limits', () => {
    render(<Form />)
    paste('tms[3,18]:https://tiles.example.org/{zoom}/{x}/{-y}.png')
    expect(field()).toHaveValue('https://tiles.example.org/{z}/{x}/{-y}.png')
    expect(screen.getByText('3-18')).toBeInTheDocument()
    expect(field()).toBeValid()
  })

  it('leaves the address alone while it is typed and translates it on leaving the field', () => {
    render(<Form />)
    type('https://tiles.example.org/{zoom}/{x}/{y}.png')
    expect(field()).toHaveValue('https://tiles.example.org/{zoom}/{x}/{y}.png')
    fireEvent.blur(field())
    expect(field()).toHaveValue(TILES)
    expect(field()).toBeValid()
  })

  it('keeps the test button when leaving the field changes address and zoom limits', () => {
    render(<Form />)
    type('tms[3,18]:https://tiles.example.org/{zoom}/{x}/{y}.png')
    const button = testButton()
    expect(button).toBeEnabled()
    fireEvent.blur(field())
    expect(screen.getByText('3-18')).toBeInTheDocument()
    expect(testButton()).toBe(button)
  })

  it('names what to write instead of {s}', () => {
    render(<Form address="https://{s}.example.org/{z}/{x}/{y}.png" />)
    fireEvent.blur(field())
    expect(field()).toHaveAccessibleDescription(/zum Beispiel \{switch:a,b,c\}/)
    expect(testButton()).toBeDisabled()
  })

  it('does not take the south of an extent for a server list', () => {
    render(<Form address="https://maps.example.org/wms?BBOX={s},{w},{n},{e}" />)
    fireEvent.blur(field())
    expect(field()).toHaveAccessibleDescription(/unbekannten Platzhalter/)
  })

  it('does not translate a stored address that nobody edits', () => {
    const stored = 'https://tiles.example.org/{z}/{x}/{y}.png?place=%7Bx%7D'
    render(<Form address={stored} stored={stored} />)
    fireEvent.blur(field())
    expect(field()).toHaveValue(stored)
  })

  it('explains an address after a pause or on leaving the field, not while typing', () => {
    vi.useFakeTimers()
    const pause = () => act(() => void vi.advanceTimersByTime(ADDRESS_ERROR_DELAY_MS))
    try {
      render(<Form />)
      // An untouched field only says that it is needed.
      expect(field()).toHaveAccessibleDescription(/leer/)
      expect(field()).toBeValid()
      type('https://tiles')
      expect(field()).not.toHaveAccessibleDescription()
      expect(testButton()).toBeDisabled()
      pause()
      expect(field()).toHaveAccessibleDescription(/welche Kachel/)
      expect(field()).toBeInvalid()

      // The message stays while the correction is typed and goes with the last key.
      type('https://tiles.example.org/{z}/{x}')
      expect(field()).toBeInvalid()
      type(TILES)
      expect(field()).toBeValid()
      expect(testButton()).toBeEnabled()

      // Leaving the field turns this one into an address that works.
      type('https://tiles.example.org/{zoom}/{x}/{y}.png')
      pause()
      expect(field()).toBeValid()
      expect(testButton()).toBeEnabled()

      type('')
      fireEvent.blur(field())
      expect(field()).toHaveAccessibleDescription(/leer/)
      expect(field()).toBeInvalid()
    } finally {
      vi.useRealTimers()
    }
  })

  const AREA = { bounds_west: '10', bounds_south: '47', bounds_east: '12', bounds_north: '48' }
  it.each([
    // One level lower than tiles of 256 pixels.
    { tiles: { tile_size: 512 }, address: TILES, url: 'https://tiles.example.org/8/135/86.png' },
    { tiles: AREA, address: TILES, url: 'https://tiles.example.org/8/135/89.png' },
    {
      tiles: { ...AREA, tile_size: 512 },
      address: 'https://maps.example.org/{bbox-epsg-3857}/{width}x{height}',
      url: expect.stringMatching(/\/512x512$/),
    },
    // An unfinished area does not count yet.
    { tiles: { ...AREA, bounds_north: '' }, address: TILES, url: 'https://tiles.example.org/9/270/173.png' },
  ])('tests the tile $url', async ({ tiles, address, url }) => {
    viewportMock.load.mockReturnValue({ center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' })
    fetchMock.mockResolvedValue(new Response(null, { status: 404 }))
    render(<Form address={address} tiles={tiles} />)
    fireEvent.click(testButton())
    const inArea = 'bounds_north' in tiles && tiles.bounds_north !== ''
    expect(await screen.findByText(inArea ? /in der Mitte des Kartengebiets/ : /für diesen Ausschnitt/)).toBeVisible()
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith(url, expect.anything())
  })

  it('tests an explicit area without waiting for or reading the account camera', async () => {
    viewportMock.ready.mockImplementation((userId: string | undefined) => userId === undefined)
    fetchMock.mockResolvedValue(new Response(null, { status: 404 }))
    render(<Form address={TILES} tiles={AREA} />)
    expect(viewportMock.ready).toHaveBeenLastCalledWith(undefined)
    expect(testButton()).toBeEnabled()
    expect(fetchMock).not.toHaveBeenCalled()
    fireEvent.click(testButton())
    expect(await screen.findByText(/in der Mitte des Kartengebiets/)).toBeVisible()
    expect(viewportMock.load).not.toHaveBeenCalled()
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith('https://tiles.example.org/8/135/89.png', expect.anything())
  })

  it.each([{}, { ...AREA, bounds_north: '' }])('waits for the account camera without a complete area', tiles => {
    viewportMock.ready.mockReturnValue(false)
    render(<Form address={TILES} tiles={tiles} />)
    expect(viewportMock.ready).toHaveBeenLastCalledWith('preview-account')
    expect(testButton()).toBeDisabled()
    fireEvent.click(testButton())
    expect(fetchMock).not.toHaveBeenCalled()
    expect(viewportMock.load).not.toHaveBeenCalled()
  })

  it('keeps an invalid quadkey zoom range disabled with an explicit area', () => {
    render(<Form address="https://tiles.example.org/{quadkey}.png" min="0" max="0" tiles={AREA} />)
    expect(testButton()).toBeDisabled()
    fireEvent.click(testButton())
    expect(fetchMock).not.toHaveBeenCalled()
    expect(viewportMock.load).not.toHaveBeenCalled()
  })

  it.each([370, -350])('tests the visible world copy at longitude %i', async longitude => {
    viewportMock.load.mockReturnValue({ center: [longitude, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' })
    fetchMock.mockResolvedValue(new Response(null, { status: 404 }))
    render(<Form address={TILES} />)
    fireEvent.click(testButton())
    expect(await screen.findByText(/keine Kachel/)).toBeVisible()
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith('https://tiles.example.org/9/270/173.png', expect.anything())
  })

  it('shows a tile of the section the main map showed last', async () => {
    viewportMock.load.mockReturnValue({ center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' })
    // The map ignores the content type and decodes what it gets.
    fetchMock.mockResolvedValue(new Response('image', { headers: { 'content-type': 'application/octet-stream' } }))
    const { unmount } = render(<Form address={TILES} />)
    fireEvent.click(testButton())
    expect(testButton()).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByText('Kachel wird geladen …')).toBeInTheDocument()
    fireEvent.click(testButton())
    expect(await screen.findByRole('img', { name: 'Geladene Kachel' })).toHaveAttribute('src', 'blob:tile')
    // One level below the zoom of the map, as for its own tiles of 256 pixels.
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith('https://tiles.example.org/9/270/173.png', expect.anything())
    expect(testButton()).toHaveAttribute('aria-disabled', 'false')
    expect(URL.revokeObjectURL).not.toHaveBeenCalled()
    unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:tile')
  })

  it.each([
    { stored: { center: [10, 50], zoom: 8 }, address: TILES, min: '0', max: '1', tile: '1/1/0' },
    { stored: { center: [10, 50], zoom: 1 }, address: TILES, min: '4', max: '22', tile: '4/8/5' },
    { stored: { center: [10, 50], zoom: 0 }, address: TILES, min: '0', max: '0', tile: '0/0/0' },
    // Zoom 0 has no quadkey.
    {
      stored: { center: [10, 50], zoom: 0 },
      address: 'https://tiles.example.org/{quadkey}.png',
      min: '0',
      max: '1',
      tile: '1',
    },
    // A stored position that cannot be used counts as none.
    { stored: { center: 'here', zoom: 8 }, address: TILES, min: '0', max: '2', tile: '2/2/1' },
  ])('requests tile $tile', async ({ stored, address, min, max, tile }) => {
    viewportMock.load.mockReturnValue(
      Array.isArray(stored.center) ? ({ ...stored, viewMode: 'tracks', baseStyle: 'osm' } as StoredViewport) : null,
    )
    fetchMock.mockRejectedValue(new TypeError('Failed to fetch'))
    render(<Form address={address} min={min} max={max} />)
    fireEvent.click(testButton())
    expect(await screen.findByText(/nicht erreichbar/)).toBeInTheDocument()
    expect(fetchMock).toHaveBeenCalledWith(`https://tiles.example.org/${tile}.png`, expect.anything())
  })

  it('does not request a quadkey tile when the range ends below zoom 1', () => {
    render(<Form address="https://tiles.example.org/{quadkey}.png" min="0" max="0" />)
    expect(testButton()).toBeDisabled()
    fireEvent.click(testButton())
    expect(fetchMock).not.toHaveBeenCalled()
    expect(screen.queryByText(/nicht erreichbar/)).not.toBeInTheDocument()
  })

  it.each<[string, () => Promise<Response>, RegExp]>([
    ['a missing tile', async () => new Response('', { status: 404 }), /bei Zoom 7 keine Kachel \(Status 404\)/],
    ['an empty answer', async () => new Response(null, { status: 204 }), /keine Kachel \(Status 204\)/],
    ['a tile that is gone', async () => new Response('', { status: 410 }), /keine Kachel \(Status 410\)/],
    ['a refused request', async () => new Response('', { status: 403 }), /lehnt die Anfrage ab \(Status 403\)/],
    ['a server error', async () => new Response('', { status: 503 }), /gerade nicht beantworten \(Status 503\)/],
    ['too many requests', async () => new Response('', { status: 429 }), /gerade nicht beantworten \(Status 429\)/],
    [
      'an image format maps cannot draw',
      async () => new Response('<svg/>', { headers: { 'content-type': 'image/svg+xml' } }),
      /Bildformat, das die Karte nicht anzeigen kann \(image\/svg\+xml\)/,
    ],
    [
      'an error page with status 200',
      async () => new Response('<error/>', { headers: { 'content-type': 'text/xml' } }),
      /nicht mit einem Bild \(text\/xml\)/,
    ],
    ['no answer', async () => Promise.reject(new TypeError('Failed to fetch')), /nicht erreichbar oder erlaubt/],
  ])('explains %s', async (_name, answer, text) => {
    fetchMock.mockImplementation(answer)
    decodeMock.mockRejectedValue(new DOMException('The source image could not be decoded.'))
    render(<Form address={TILES} />)
    fireEvent.click(testButton())
    expect(await screen.findByText(text)).toBeInTheDocument()
    // Another address starts without a result.
    fireEvent.change(field(), { target: { value: `${TILES}?v=2` } })
    expect(screen.queryByText(text)).toBeNull()
  })

  it.each([
    ['the form closes', (unmount: () => void) => unmount()],
    ['the address changes', () => void type(`${TILES}?v=2`)],
  ])('stops the test when %s', (_name, act) => {
    fetchMock.mockReturnValue(new Promise(() => {}))
    const { unmount } = render(<Form address={TILES} />)
    fireEvent.click(testButton())
    const { signal } = fetchMock.mock.calls[0][1] as RequestInit
    expect(signal?.aborted).toBe(false)
    act(unmount)
    expect(signal?.aborted).toBe(true)
  })

  it('can test an address again after a change stopped its test', async () => {
    fetchMock.mockReturnValueOnce(new Promise(() => {}))
    render(<Form address={TILES} />)
    fireEvent.click(testButton())
    type(`${TILES}?v=2`)
    type(TILES)
    expect(testButton()).toHaveAttribute('aria-disabled', 'false')
    fetchMock.mockResolvedValue(new Response('', { status: 404 }))
    fireEvent.click(testButton())
    expect(await screen.findByText(/keine Kachel/)).toBeInTheDocument()
  })

  it('gives up on a server that does not answer', async () => {
    vi.useFakeTimers()
    try {
      fetchMock.mockImplementation(
        (_url, { signal }: { signal: AbortSignal }) =>
          new Promise((_resolve, reject) => {
            signal.addEventListener('abort', () => reject(signal.reason))
          }),
      )
      render(<Form address={TILES} />)
      fireEvent.click(testButton())
      await act(() => vi.advanceTimersByTimeAsync(15_000))
      expect(screen.getByText(/nicht erreichbar/)).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  describe('of a map whose tiles the Skadia server loads', () => {
    const PLAIN = 'http://maps.example.org/{z}/{x}/{y}.png'

    beforeEach(() => setToken('test-token'))
    afterEach(() => clearToken())

    function test(answer: () => Promise<Response>) {
      fetchMock.mockImplementation(answer)
      render(<Form address={PLAIN} stored={PLAIN} proxied storedProxied proxiedTiles={PROXIED_TILES} />)
      fireEvent.click(testButton())
    }

    it('has to be saved before it can be tested', () => {
      render(<Form address={PLAIN} proxied proxiedTiles={null} />)
      fireEvent.blur(field())
      expect(field()).toBeValid()
      expect(testButton()).toBeDisabled()
      expect(testButton()).toHaveAccessibleDescription(/Speichere sie zuerst/)
    })

    it('loads the test tile from the Skadia server', async () => {
      viewportMock.load.mockReturnValue({ center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' })
      test(async () => new Response('image'))
      expect(testButton()).not.toHaveAccessibleDescription()
      expect(await screen.findByRole('img', { name: 'Geladene Kachel' })).toBeInTheDocument()
      expect(fetchMock).toHaveBeenCalledExactlyOnceWith(
        `${window.location.origin}/api/v1/map-layers/7/tiles/9/270/173?tv=abc`,
        expect.objectContaining({ cache: 'no-store' }),
      )
      const { headers } = fetchMock.mock.calls[0][1] as { headers: Headers }
      expect(headers.get('Authorization')).toBe('Bearer test-token')
    })

    it.each<[number, object, RegExp]>([
      [502, { code: 'tile_upstream_status', upstream_status: 403 }, /lehnt die Anfrage ab \(Status 403\)/],
      [502, { code: 'tile_upstream_status', upstream_status: 503 }, /gerade nicht beantworten \(Status 503\)/],
      [502, { code: 'tile_upstream_no_image' }, /nicht mit einem Bild, das die Karte anzeigen kann/],
      [502, { code: 'tile_upstream_redirect' }, /leitet auf eine andere Adresse weiter/],
      [502, { code: 'secret_missing' }, /fehlt der Schlüssel/],
      [502, { code: 'secret_unreadable' }, /nicht mehr lesen/],
      [502, { code: 'tile_upstream_too_large' }, /zu groß/],
      [504, { code: 'tile_upstream_timeout' }, /antwortet Skadia nicht/],
      [502, { code: 'tile_upstream_certificate' }, /kein gültiges Zertifikat/],
      [502, { code: 'tile_upstream_no_https' }, /bietet kein https an/],
      [429, { code: 'tile_proxy_busy' }, /lädt gerade zu viele Kacheln/],
      [429, { code: 'rate_limited' }, /lädt gerade zu viele Kacheln/],
      [403, { code: 'proxy_target_not_allowed' }, /MAP_PROXY_ALLOWED_ENDPOINTS/],
      [403, { code: 'proxy_target_blocked' }, /lädt nie vom eigenen Rechner/],
      // Answers of the Skadia server itself.
      [404, {}, /keine Kachel \(Status 404\)/],
    ])('explains status %i with %o', async (status, problem, text) => {
      test(async () => new Response(JSON.stringify(problem), { status }))
      expect(await screen.findByText(text)).toBeInTheDocument()
    })

    it('explains an answer that is not from Skadia or missing', async () => {
      test(async () => new Response('<html>', { status: 502 }))
      expect(await screen.findByText(/Status 502/)).toBeInTheDocument()
      fetchMock.mockRejectedValue(new TypeError('Failed to fetch'))
      fireEvent.click(testButton())
      expect(await screen.findByText(/Skadia ist gerade nicht erreichbar/)).toBeInTheDocument()
    })

    it('says at once when the stored address needs the Skadia server', () => {
      const props = { address: PLAIN, stored: PLAIN, storedProxied: true }
      const { rerender } = render(<Form {...props} proxied />)
      expect(field()).toBeValid()
      rerender(<Form {...props} proxied={false} />)
      expect(field()).toHaveAccessibleDescription(/Über Skadia laden/)
      expect(field()).toBeInvalid()
      expect(testButton()).toBeDisabled()
      rerender(<Form {...props} proxied />)
      expect(field()).toBeValid()
    })
  })
})
