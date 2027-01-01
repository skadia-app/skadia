import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { type TimeStep, timeFormatter } from '@/lib/wmsTime'
import { wms130 } from '@/test/wmsService'
import OverlayTime from './OverlayTime'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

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

  interface RowProps {
    of?: MapLayer | UserMapLayer
    slow?: boolean
    /** Whether the map has the images of the chosen time. */
    loaded?: boolean
    /** Whether some of them are missing. */
    incomplete?: boolean
    outdated?: number
    current?: TimeStep
    ageMinutes?: number
    /** Whether the map shows a place the overlay does not cover. */
    uncovered?: boolean
  }
  function Row({
    of = layer,
    slow = false,
    loaded = true,
    incomplete = false,
    outdated,
    current,
    ageMinutes,
    uncovered = false,
  }: RowProps) {
    const [time, setTime] = useState<TimeStep | null>(null)
    const [open, setOpen] = useState(false)
    return (
      <>
        <OverlayTime
          layer={of}
          open={open}
          onToggle={() => setOpen(!open)}
          time={time}
          onChange={setTime}
          slow={slow}
          inView={loaded ? time?.value : undefined}
          incomplete={incomplete}
          outdated={outdated}
          current={time ? undefined : current}
          ageMinutes={time ? undefined : ageMinutes}
          uncovered={uncovered}
        />
        <output>{time?.value ?? 'current'}</output>
      </>
    )
  }
  /** The button that says what is shown and folds the choice in and out. */
  const summary = () => screen.getByRole('button', { name: /^Regen (?:Aktuell|\d)/ })
  const fold = () => fireEvent.click(summary())
  const show = (props: RowProps = {}, name = 'Regen') => {
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
    )
    const page = render(<Row {...props} />, { wrapper })
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `${name} Aktuell` }))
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
    expect(screen.getByText('Die Karte wird geladen …')).toBeInTheDocument()
    expect(screen.queryByText(/^Für diese Zeit keine Daten/)).not.toBeInTheDocument()
  })

  it('has no message for a time with an image or where the map does not reach', async () => {
    const { unmount } = show()
    await listed(3)
    click('Regen: frühere Zeit')
    await waitFor(() => expect(requested).toHaveLength(1))
    expect(screen.queryByText(/keine Daten|liefert die Karte/)).not.toBeInTheDocument()
    unmount()
    show({ of: { ...layer, bounds_west: -60, bounds_south: -40, bounds_east: -50, bounds_north: -30 } })
    await listed(3)
    click('Regen: frühere Zeit')
    await Promise.resolve()
    expect(requested).toHaveLength(1)
  })

  it('reads the times again when it is opened after some minutes and keeps a chosen one that is gone', async () => {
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
    await listed(3)
    fold()
    vi.setSystemTime(Date.UTC(2031, 4, 1, 12, 8))
    fold()
    await listed(2)
    expect(list()).toHaveValue('2031-05-01T12:00:00Z')
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:30:00Z')
  })

  const slider = () => screen.getByRole<HTMLInputElement>('slider', { name: 'Regen: Zeitleiste' })
  const at = (hour: number, minute: number) =>
    timeFormatter('de')({ value: '', at: Date.UTC(2031, 4, 1, hour, minute), precision: 'time' })

  it('steps back from the displayed observation and keeps the current choice on the slider', async () => {
    times = '2031-05-01T11:40:00Z/2031-05-01T12:10:00Z/PT10M'
    const { rerender } = show()
    await listed(4)
    const current: TimeStep = { value: '2031-05-01T11:50:00Z', at: Date.UTC(2031, 4, 1, 11, 50), precision: 'time' }
    rerender(<Row current={current} />)
    expect(summary()).toHaveAccessibleName(`Regen Aktuell ${at(11, 50)}`)
    expect(list()).toHaveValue('')
    expect(slider()).toHaveValue('1')
    expect(requested).toEqual([])
    rerender(<Row current={current} ageMinutes={31} />)
    expect(screen.getByText(`Das Bild ist nicht mehr aktuell. Aufnahme: ${at(11, 50)}.`)).toBeInTheDocument()
    expect(screen.queryByText(/Noch kein neuer Stand/)).not.toBeInTheDocument()
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('2031-05-01T11:40:00Z')
  })

  it('changes the map when the slider rests on a time', async () => {
    show()
    await listed(3)
    // The present is between the second and the last time.
    expect(slider()).toHaveValue('1')
    expect(slider()).toHaveAttribute('aria-valuetext', 'Aktuell')
    fireEvent.change(slider(), { target: { value: '2' } })
    expect(summary()).toHaveAccessibleName(`Regen ${at(12, 10)}`)
    fireEvent.change(slider(), { target: { value: '0' } })
    expect(slider()).toHaveAttribute('aria-valuetext', at(11, 50))
    expect(chosen()).toBe('current')
    await waitFor(() => expect(chosen()).toBe('2031-05-01T11:50:00Z'))
    expect(requested.filter(address => address.includes('12:10') || address.includes('12%3A10'))).toEqual([])
    const current = screen.getByRole('button', { name: 'Regen: aktuellen Stand zeigen' })
    current.focus()
    fireEvent.click(current)
    expect(chosen()).toBe('current')
    // The keyboard stays where it is.
    expect(current).toHaveFocus()
    expect(current).toHaveAttribute('aria-disabled', 'true')
    expect(slider()).toHaveValue('1')
  })

  it('shows the times around the present on the slider, or around a chosen one far from it', async () => {
    times = '2031-05-01T00:00:00Z/2031-05-01T23:00:00Z/PT10M'
    show()
    await listed(139)
    const hour = (hours: number, minutes: number) => at(hours, minutes).split(', ')[1]
    const section = () => [...slider().parentElement!.querySelectorAll('span')].map(end => end.textContent)
    expect(section()).toEqual([hour(10, 10), hour(14, 0)])
    // Within the section it stays where it is.
    fireEvent.change(list(), { target: { value: '2031-05-01T14:00:00Z' } })
    expect(section()).toEqual([hour(10, 10), hour(14, 0)])
    click('Regen: spätere Zeit')
    expect(section()).toEqual([hour(12, 20), hour(16, 10)])
    fireEvent.change(list(), { target: { value: '2031-05-01T00:20:00Z' } })
    expect(section()).toEqual([hour(0, 0), hour(3, 50)])
    fireEvent.change(list(), { target: { value: '' } })
    expect(section()).toEqual([hour(10, 10), hour(14, 0)])
  })

  it('has no slider for a single time', async () => {
    times = '2031-05-01T12:00:00Z'
    show()
    await listed(1)
    expect(screen.queryByRole('slider')).not.toBeInTheDocument()
  })

  it('plays the times without checking or announcing each of them, also folded', async () => {
    const { rerender } = show()
    await listed(3)
    rerender(<Row loaded={false} slow />)
    click('Regen: Zeiten abspielen')
    expect(chosen()).toBe('2031-05-01T11:50:00Z')
    expect(screen.queryByText('Die Karte wird geladen …')).not.toBeInTheDocument()
    fold()
    rerender(<Row />)
    await waitFor(() => expect(chosen()).toBe('2031-05-01T12:10:00Z'), { timeout: 3000 })
    expect(requested).toEqual([])
    fold()
    // The last one stays and is checked.
    expect(await screen.findByRole('button', { name: 'Regen: Zeiten abspielen' })).toBeInTheDocument()
    await waitFor(() => expect(requested).toHaveLength(1))
  })

  it('stops playing when the user chooses a time', async () => {
    show()
    await listed(3)
    click('Regen: Zeiten abspielen')
    click('Regen: Abspielen anhalten')
    expect(chosen()).toBe('2031-05-01T11:50:00Z')
    click('Regen: Zeiten abspielen')
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:00:00Z')
    expect(screen.getByRole('button', { name: 'Regen: Zeiten abspielen' })).toBeInTheDocument()
  })

  it('loads the list again when it is used after some minutes', async () => {
    show()
    await listed(3)
    times = '2031-05-01T11:50:00Z/2031-05-01T12:20:00Z/PT10M'
    click('Regen: frühere Zeit')
    vi.setSystemTime(Date.UTC(2031, 4, 1, 12, 8))
    expect(list().options).toHaveLength(4)
    fireEvent.change(list(), { target: { value: '2031-05-01T12:10:00Z' } })
    expect(chosen()).toBe('2031-05-01T12:10:00Z')
    await listed(4)
  })

  it('steps and plays only through times the service still has', async () => {
    show()
    await listed(3)
    times = '2031-05-01T14:00:00Z/2031-05-01T14:20:00Z/PT10M'
    vi.setSystemTime(Date.UTC(2031, 4, 1, 14, 12))
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('current')
    expect(screen.getByText('Zeiten werden geladen …')).toBeInTheDocument()
    await waitFor(() => expect(chosen()).toBe('2031-05-01T14:10:00Z'))
    expect(screen.queryByText('Zeiten werden geladen …')).not.toBeInTheDocument()
    fireEvent.change(list(), { target: { value: '' } })
    times = '2031-05-01T15:00:00Z/2031-05-01T15:20:00Z/PT10M'
    vi.setSystemTime(Date.UTC(2031, 4, 1, 15, 12))
    click('Regen: Zeiten abspielen')
    // What the user does meanwhile counts.
    click('Regen: spätere Zeit')
    await waitFor(() => expect(chosen()).toBe('2031-05-01T15:20:00Z'))
    expect(screen.getByRole('button', { name: 'Regen: Zeiten abspielen' })).toBeInTheDocument()
    fireEvent.change(list(), { target: { value: '' } })
    click('Regen: Zeiten abspielen')
    expect(chosen()).toBe('2031-05-01T15:00:00Z')
  })

  it('does not begin to play in the background, and a button without a time does not stop it', async () => {
    show()
    await listed(3)
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    vi.setSystemTime(Date.UTC(2031, 4, 1, 12, 8))
    click('Regen: Zeiten abspielen')
    expect(screen.getByText('Zeiten werden geladen …')).toBeInTheDocument()
    visibility.mockReturnValue('hidden')
    await waitFor(() => expect(screen.queryByText('Zeiten werden geladen …')).not.toBeInTheDocument())
    expect(chosen()).toBe('current')
    expect(screen.getByRole('button', { name: 'Regen: Zeiten abspielen' })).toBeInTheDocument()
    visibility.mockRestore()
    click('Regen: Zeiten abspielen')
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('2031-05-01T11:50:00Z')
    expect(screen.getByRole('button', { name: 'Regen: Abspielen anhalten' })).toBeInTheDocument()
  })

  it('does not ask again at once for a list the service refuses', async () => {
    show()
    await listed(3)
    let asked = 0
    vi.stubGlobal('fetch', async (address: string) => {
      if (address.includes('GetCapabilities')) asked++
      return new Response('', { status: 503 })
    })
    vi.setSystemTime(Date.UTC(2031, 4, 1, 12, 8))
    click('Regen: frühere Zeit')
    await waitFor(() => expect(chosen()).toBe('2031-05-01T12:00:00Z'))
    expect(await screen.findByText(/lassen sich gerade nicht laden/)).toBeInTheDocument()
    click('Regen: frühere Zeit')
    expect(chosen()).toBe('2031-05-01T11:50:00Z')
    expect(asked).toBe(1)
  })

  it.each([
    ['ends when the service has no images', () => new Response('', { status: 503 }), '2031-05-01T12:00:00Z'],
    ['goes on when only some are missing', image, '2031-05-01T12:10:00Z'],
  ])('playing %s', async (_, answer, last) => {
    tile = answer
    show({ incomplete: true })
    await listed(3)
    click('Regen: Zeiten abspielen')
    await waitFor(() => expect(chosen()).toBe('2031-05-01T12:00:00Z'), { timeout: 3000 })
    expect(await screen.findByRole('button', { name: 'Regen: Zeiten abspielen' }, { timeout: 3000 })).toBeVisible()
    expect(chosen()).toBe(last)
  })

  it('says how old the current state is when it cannot be renewed', () => {
    show({ outdated: Date.UTC(2031, 4, 1, 11, 40, 12) })
    expect(screen.getByText(`Noch kein neuer Stand. Zuletzt geladen: ${at(11, 40)}.`)).toBeInTheDocument()
  })

  it('says that images are missing or that the place is not covered, so that nobody takes the map for dry', async () => {
    const missing = /^Ein Teil der Karte fehlt/
    const { rerender } = show({ incomplete: true })
    expect(screen.getByText(missing)).toBeInTheDocument()
    expect(screen.queryByText(/hat diese Karte keine Daten/)).not.toBeInTheDocument()
    await listed(3)
    // For a chosen time the check of the middle of the map may explain more.
    click('Regen: frühere Zeit')
    expect(await screen.findByText(missing)).toBeInTheDocument()
    rerender(<Row uncovered />)
    expect(screen.getByText('In der Kartenmitte hat diese Karte keine Daten.')).toBeInTheDocument()
    expect(screen.queryByText(missing)).not.toBeInTheDocument()
  })

  it('has one message when a whole time cannot be loaded', async () => {
    tile = () => new Response('', { status: 503 })
    show({ incomplete: true })
    await listed(3)
    click('Regen: frühere Zeit')
    expect(await screen.findByText(/^Der Dienst liefert die Karte/)).toBeInTheDocument()
    expect(screen.queryByText(/^Ein Teil der Karte fehlt/)).not.toBeInTheDocument()
  })

  it('keeps the radar legend local and distinguishes a deleted image from a place without coverage', async () => {
    const key = ['2031/05/01/OPERA/COMP/OPERA', '20310501T1155', '0', 'DBZH.tiff'].join('@')
    const radar = {
      scope: 'instance',
      is_system: true,
      source_kind: 'radar_composite',
      key: 'eumetnet_radar',
      name: 'Regen',
      time_mode: 'none',
    } as MapLayer
    const fetch = vi.fn(async (_address: string, init: RequestInit) =>
      init.method === 'HEAD'
        ? new Response(null, { status: 404 })
        : xml(
            `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>${key}</Key></Contents></ListBucketResult>`,
          ),
    )
    vi.stubGlobal('fetch', fetch)
    show({ of: radar })
    await listed(1)
    expect(fetch).toHaveBeenCalledTimes(2)
    click('Legende zu Regen')
    expect(screen.getByText('≥ 7 dBZ')).toBeVisible()
    expect(screen.getByText('Keine Daten')).toBeVisible()
    expect(fetch).toHaveBeenCalledTimes(2)
    click('Regen: frühere Zeit')
    expect(await screen.findByText('Für diese Zeit gibt es keine Daten.')).toBeVisible()
    expect(fetch).toHaveBeenLastCalledWith(
      expect.stringContaining(key),
      expect.objectContaining({ method: 'HEAD', cache: 'no-store' }),
    )
  })

  it('uses the translated name of a shipped overlay for the time controls', async () => {
    const radar = {
      ...layer,
      scope: 'instance',
      is_system: true,
      key: 'dwd_rain_radar',
      name: 'Rain radar',
    } as MapLayer
    show({ of: radar }, 'Regenradar Deutschland')
    const select = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Zeit für Regenradar Deutschland' })
    await waitFor(() => expect(select.options).toHaveLength(4))
    expect(screen.getByRole('slider', { name: 'Regenradar Deutschland: Zeitleiste' })).toBeInTheDocument()
  })

  it('tells the forecast of a shipped radar from its measurements and explains the map', async () => {
    const radar = { ...layer, scope: 'instance', is_system: true, key: 'dwd_rain_radar' } as unknown as MapLayer
    const { unmount } = show({ of: radar })
    expect(screen.getByText(/keine Daten, nicht trocken/)).toBeInTheDocument()
    await listed(3)
    const forecast = () => screen.queryByText('Vorhersage, keine Messung.')
    expect(forecast()).not.toBeInTheDocument()
    click('Regen: spätere Zeit')
    expect(chosen()).toBe('2031-05-01T12:10:00Z')
    expect(forecast()).toBeInTheDocument()
    click('Regen: frühere Zeit')
    expect(forecast()).not.toBeInTheDocument()
    unmount()
    show()
    await listed(3)
    click('Regen: spätere Zeit')
    expect(forecast()).not.toBeInTheDocument()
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

  it('offers the legend of the service, if it has one', async () => {
    const { unmount } = show()
    await listed(3)
    expect(screen.queryByRole('button', { name: /^Legende/ })).not.toBeInTheDocument()
    unmount()
    times += `</Dimension><Style><Name>s</Name><LegendURL><Format>image/png</Format><OnlineResource
      xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="https://maps.example.org/l.png"/></LegendURL></Style><Dimension name="x">`
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Legende zu Regen' }))
    expect(screen.getByRole('img')).toHaveAttribute('src', 'https://maps.example.org/l.png')
  })
})
