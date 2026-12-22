import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { UserMapLayer } from '@/api/mapLayers'
import { type TimeStep, timeFormatter } from '@/lib/wmsTime'
import { wms130 } from '@/test/wmsService'
import OverlayTime from './OverlayTime'

const layer = {
  id: 1,
  name: 'Regen',
  role: 'overlay',
  source_kind: 'raster_tiles',
  time_mode: 'wms',
  url_template:
    'https://maps.example.org/wms?SERVICE=WMS&LAYERS=rain&TIME={time}&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}',
} as UserMapLayer

const image = () => new Response(new Uint8Array([1]), { headers: { 'content-type': 'image/png' } })
const xml = (text: string) => new Response(text, { headers: { 'content-type': 'text/xml' } })

describe('OverlayTime', () => {
  let times: string
  let tile: () => Response
  const requested: string[] = []
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date'], now: Date.UTC(2031, 4, 1, 12, 2) })
    times = '2031-05-01T11:50:00Z/2031-05-01T12:10:00Z/PT10M'
    tile = image
    requested.length = 0
    vi.stubGlobal('createImageBitmap', async () => ({ close() {} }))
    vi.stubGlobal('fetch', async (address: string) => {
      if (address.includes('GetCapabilities')) {
        return xml(wms130({ layers: `<Layer><Name>rain</Name><Dimension name="time">${times}</Dimension></Layer>` }))
      }
      requested.push(address)
      return tile()
    })
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  function Row({ of = layer, slow = false }: { of?: UserMapLayer; slow?: boolean }) {
    const [time, setTime] = useState<TimeStep | null>(null)
    return (
      <>
        <OverlayTime layer={of} time={time} onChange={setTime} slow={slow} />
        <output>{time?.value ?? 'current'}</output>
      </>
    )
  }
  /** The button that says what is shown and folds the choice in and out. */
  const summary = () => screen.getByRole('button', { name: /^Regen (?:Aktuell|\d)/ })
  const fold = () => fireEvent.click(summary())
  const show = (of?: UserMapLayer) => {
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
    )
    const page = render(<Row of={of} />, { wrapper })
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    fold()
    return page
  }
  const list = () => screen.getByRole<HTMLSelectElement>('combobox', { name: 'Zeit für Regen' })
  const listed = (count: number) => waitFor(() => expect(list().options).toHaveLength(count + 1))
  const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
  const chosen = () => screen.getByText(/^(?:current|2031-.*)$/, { selector: 'output' }).textContent

  it('steps through the times of the service, from the current state on', async () => {
    show()
    await listed(3)
    expect(chosen()).toBe('current')
    expect(list()).toHaveDisplayValue('Aktuell')
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:10:00Z')
    expect(screen.getByRole('button', { name: 'Regen: spätere Zeit' })).toHaveAttribute('aria-disabled', 'true')
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:10:00Z')
    fireEvent.change(list(), { target: { value: '' } })
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('2031-05-01T12:00:00Z')
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('2031-05-01T11:50:00Z')
  })

  it.each([
    ['a text instead of an image', () => xml('<ServiceExceptionReport/>'), /^Für diese Zeit keine Daten/],
    ['an error of the request', () => new Response('', { status: 400 }), /^Für diese Zeit keine Daten/],
    ['an error of the service', () => new Response('', { status: 503 }), /^Der Dienst liefert die Karte/],
    ['no access', () => new Response('', { status: 403 }), /^Der Dienst liefert die Karte/],
  ])('says why the map stays empty: %s', async (_, answer, message) => {
    tile = answer
    vi.stubGlobal('createImageBitmap', async () => {
      throw new Error('no image')
    })
    show()
    await listed(3)
    expect(requested).toEqual([])
    click('Regen: frühere Zeit')
    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(requested).toHaveLength(1)
    expect(new URL(requested[0]).searchParams.get('TIME')).toBe('2031-05-01T12:00:00Z')
    // The current state is not checked and has no message.
    fireEvent.change(list(), { target: { value: '' } })
    expect(screen.queryByText(message)).not.toBeInTheDocument()
    expect(requested).toHaveLength(1)
  })

  it('says that the map still shows the former time instead of what its middle has', async () => {
    tile = () => new Response('', { status: 400 })
    const { rerender } = show()
    await listed(3)
    click('Regen: frühere Zeit')
    expect(await screen.findByText(/^Für diese Zeit keine Daten/)).toBeInTheDocument()
    rerender(<Row slow />)
    expect(screen.getByText('Die Karte für diese Zeit wird geladen …')).toBeInTheDocument()
    expect(screen.queryByText(/^Für diese Zeit keine Daten/)).not.toBeInTheDocument()
  })

  it('has no message for a time with an image or where the map does not reach', async () => {
    const { unmount } = show()
    await listed(3)
    click('Regen: frühere Zeit')
    await waitFor(() => expect(requested).toHaveLength(1))
    expect(screen.queryByText(/keine Daten|liefert die Karte/)).not.toBeInTheDocument()
    unmount()
    show({ ...layer, bounds_west: -60, bounds_south: -40, bounds_east: -50, bounds_north: -30 })
    await listed(3)
    click('Regen: frühere Zeit')
    await Promise.resolve()
    expect(requested).toHaveLength(1)
  })

  it('reads the times again when it is opened and keeps a chosen one that is gone', async () => {
    show()
    await listed(3)
    expect(summary()).toHaveAccessibleName('Regen Aktuell')
    click('Regen: frühere Zeit')
    fold()
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    const shown = timeFormatter('de')({ value: '', at: Date.UTC(2031, 4, 1, 12), precision: 'time' })
    expect(summary()).toHaveAccessibleName(`Regen ${shown}`)
    times = '2031-05-01T12:30:00Z'
    fold()
    await listed(2)
    expect(list()).toHaveValue('2031-05-01T12:00:00Z')
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:30:00Z')
  })

  it('says when there are no times or the service does not answer', async () => {
    times = ''
    const { unmount } = show()
    expect(await screen.findByText('Der Dienst nennt keine Zeiten.')).toBeInTheDocument()
    unmount()
    vi.stubGlobal('fetch', async () => {
      throw new TypeError('failed')
    })
    show()
    expect(await screen.findByText(/lassen sich gerade nicht laden/)).toBeInTheDocument()
    expect(list()).toHaveDisplayValue('Aktuell')
  })
})
