import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { emptyLayerForm, type MapLayerForm } from '@/lib/mapLayerForm'
import { wms130 } from '@/test/wmsService'
import { tileGrid, tileLayer, tileTemplate, wmts } from '@/test/wmtsService'
import MapServiceField from './MapServiceField'

const layer = (name: string, content = '') =>
  `<Layer><Name>${name}</Name><Title>Karte ${name}</Title>${content}</Layer>`

const SERVICE = wms130({
  service: '<LayerLimit>2</LayerLimit><Fees>Frei &lt;b&gt;für alle&lt;/b&gt;</Fees>',
  layers: `<Layer><Title>Alles</Title>
    <Layer><Title>Gelände</Title><CRS>EPSG:3857</CRS>
      ${layer('relief', '<Style><Name>grau</Name><Title>Grau</Title></Style><Style><Name>bunt</Name><Title>Bunt</Title></Style>')}
      ${layer('hang')}${layer('hoehe')}
    </Layer>
    ${layer('utm', '<CRS>EPSG:25832</CRS>')}${layer('a1')}${layer('a2')}${layer('a3')}${layer('a4')}${layer('a5')}
  </Layer>`,
})

function Form() {
  const [form, setForm] = useState<MapLayerForm>({ ...emptyLayerForm('base'), name: 'Before' })
  return (
    <>
      <MapServiceField id="service" form={form} onChange={setForm} />
      <button type="button" onClick={() => setForm({ ...form, url_template: 'https://other.example/{z}/{x}/{y}' })}>
        change address
      </button>
      <output>{JSON.stringify(form)}</output>
    </>
  )
}

const filled = () => JSON.parse(document.querySelector('output')?.textContent ?? '')
const enter = (address: string) =>
  fireEvent.change(screen.getByLabelText('Adresse des Dienstes'), { target: { value: address } })
const loadButton = () => screen.getByRole('button', { name: 'Ebenen anzeigen', hidden: true })
const box = (name: RegExp) => screen.getByRole('checkbox', { name, hidden: true })

function answer(body: string, init?: ResponseInit) {
  const request = vi.fn((_url: string, _options: RequestInit) => Promise.resolve(new Response(body, init)))
  vi.stubGlobal('fetch', request)
  return request
}

async function open(body = SERVICE) {
  const request = answer(body)
  render(<Form />)
  enter('https://maps.example.org/wms')
  fireEvent.click(loadButton())
  await screen.findByText(/ von Beispielland: \d+ Ebenen?$/)
  return request
}

afterEach(() => vi.unstubAllGlobals())

describe('MapServiceField', () => {
  it('fills every field of the form with the chosen layers', async () => {
    await open()
    fireEvent.click(box(/Karte hang/))
    fireEvent.click(box(/Karte relief/))
    const order = screen.getByRole('list', { name: 'Gewählte Ebenen, die unterste zuerst', hidden: true })
    expect(
      within(order)
        .getAllByRole('listitem', { hidden: true })
        .map(item => item.textContent),
    ).toEqual([expect.stringContaining('Karte hang'), expect.stringContaining('Karte relief')])
    fireEvent.change(screen.getByLabelText('Stil für „Karte relief“'), { target: { value: 'bunt' } })
    fireEvent.click(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true }))
    expect(filled()).toMatchObject({
      name: 'Karte hang, Karte relief',
      role: 'overlay',
      attribution: 'Karten von Beispielland',
      tile_size: 512,
    })
    expect(filled().url_template).toContain('&LAYERS=hang,relief&STYLES=,bunt&')
    expect(screen.getByText(/Die Felder sind ausgefüllt/)).toHaveTextContent('„Adresse testen“')
    expect(document.querySelector('details')).not.toHaveAttribute('open')

    fireEvent.click(screen.getByRole('button', { name: 'change address' }))
    expect(screen.queryByText(/Die Felder sind ausgefüllt/)).not.toBeInTheDocument()
  })

  it('shows unusable layers with the reason', async () => {
    await open()
    expect(box(/Karte utm/)).toBeDisabled()
    expect(box(/Karte utm/)).toHaveAccessibleDescription(/nicht in der Projektion der Karte/)
    expect(box(/Karte relief/)).toHaveAccessibleDescription('Gelände › relief')
  })

  it('allows only as many layers as the service', async () => {
    await open()
    expect(screen.queryByRole('button', { name: 'Felder ausfüllen', hidden: true })).not.toBeInTheDocument()
    fireEvent.click(box(/Karte hang/))
    fireEvent.click(box(/Karte relief/))
    expect(box(/Karte hoehe/)).toBeDisabled()
    expect(screen.getByText(/höchstens 2 Ebenen/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Ebenen suchen'), { target: { value: 'hoehe' } })
    fireEvent.click(screen.getByRole('button', { name: '„Karte hang“ entfernen', hidden: true }))
    expect(box(/Karte hoehe/)).toBeEnabled()
  })

  it('keeps the focus in the form when a chosen layer is removed', async () => {
    await open()
    fireEvent.click(box(/Karte hang/))
    fireEvent.click(box(/Karte relief/))
    const remove = (title: string) => screen.getByRole('button', { name: `„Karte ${title}“ entfernen`, hidden: true })
    fireEvent.click(remove('hang'))
    expect(remove('relief')).toHaveFocus()
    fireEvent.click(remove('relief'))
    expect(screen.getByLabelText('Adresse des Dienstes')).toHaveFocus()
  })

  it('asks how the map is used and starts with what the service says', async () => {
    await open(
      wms130({
        images: 'https://images.example.net/ows',
        layers: `<Layer><CRS>EPSG:3857</CRS>${layer('netz')}${layer('luftbild').replace('<Layer>', '<Layer opaque="1">')}</Layer>`,
      }),
    )
    const role = (name: string) => screen.getByRole('radio', { name, hidden: true })
    fireEvent.click(box(/Karte luftbild/))
    expect(role('Karte (Basis)')).toBeChecked()
    fireEvent.click(box(/Karte luftbild/))
    fireEvent.click(box(/Karte netz/))
    expect(role('Overlay')).toBeChecked()
    expect(screen.getByText('Die Kartenbilder kommen von images.example.net.')).toBeInTheDocument()
    fireEvent.click(role('Karte (Basis)'))
    fireEvent.click(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true }))
    expect(filled().role).toBe('base')
    expect(filled().url_template).toContain('FORMAT=image/jpeg&TRANSPARENT=FALSE')
  })

  it('says why layers cannot be combined', async () => {
    await open(
      wms130({
        layers: `<Layer>${layer('a', '<CRS>EPSG:3857</CRS>')}${layer('b', '<CRS>EPSG:900913</CRS>')}</Layer>`,
      }),
    )
    fireEvent.click(box(/Karte a/))
    fireEvent.click(box(/Karte b/))
    expect(screen.getByText(/lassen sich nicht verbinden/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true })).toBeDisabled()
  })

  it('replaces the chosen layer when a map can have only one', async () => {
    const template = tileTemplate('https://a.example/{TileMatrix}/{TileCol}/{TileRow}')
    await open(
      wmts(tileLayer({ name: 'a', content: template }) + tileLayer({ name: 'b', content: template }) + tileGrid()),
    )
    const radio = (name: RegExp) => screen.getByRole('radio', { name, hidden: true })
    fireEvent.click(radio(/Karte a/))
    fireEvent.click(radio(/Karte b/))
    expect(radio(/Karte a/)).not.toBeChecked()
    expect(radio(/Karte b/)).toBeChecked()
    fireEvent.click(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true }))
    expect(filled()).toMatchObject({ name: 'Karte b', url_template: 'https://a.example/{z}/{x}/{y}', max_zoom: '3' })
  })

  it('shows the terms of the provider as text', async () => {
    await open()
    expect(screen.getByText('Frei <b>für alle</b>')).toBeInTheDocument()
  })

  it('finds layers by title, name and group', async () => {
    const many = Array.from({ length: 150 }, (_, i) => layer(`n${i}`)).join('')
    await open(wms130({ layers: `<Layer><CRS>EPSG:3857</CRS>${layer('relief')}${many}</Layer>` }))
    const list = screen.getByRole('list', { hidden: true })
    const shown = () => within(list).queryAllByRole('checkbox', { hidden: true })
    expect(shown()).toHaveLength(100)
    expect(screen.getByText(/^51 weitere Ebenen/)).toBeInTheDocument()
    const search = screen.getByLabelText('Ebenen suchen')
    fireEvent.change(search, { target: { value: 'KARTE  rel' } })
    expect(shown()).toHaveLength(1)
    fireEvent.change(search, { target: { value: 'xyz' } })
    expect(screen.getByText('Keine Ebene passt zur Suche.')).toBeInTheDocument()
  })

  it.each([
    [SERVICE, 403, /lehnt die Anfrage ab \(Status 403\)\. Kennst du die Adresse/],
    ['<html><body>Hello</body></html>', 200, /antwortet kein Kartendienst/],
    [
      '<ServiceExceptionReport><ServiceException>&lt;i&gt;Broken</ServiceException></ServiceExceptionReport>',
      200,
      /meldet einen Fehler: <i>Broken/,
    ],
  ])('explains why nothing is listed (%#)', async (body, status, text) => {
    answer(body, { status })
    render(<Form />)
    enter('https://maps.example.org/wms')
    fireEvent.click(loadButton())
    expect(await screen.findByText(text)).toBeInTheDocument()
    enter('https://maps.example.org/wms2')
    expect(screen.queryByText(text)).not.toBeInTheDocument()
  })

  it.each([
    [
      'too_large',
      /zu groß \(mehr als 10 MB\)/,
      () => Promise.resolve(new Response('x', { headers: { 'content-length': '10485761' } })),
    ],
    ['unreachable', /erlaubt keinen direkten Abruf/, () => Promise.reject(new TypeError('Failed to fetch'))],
  ])('explains that a service is %s', async (_, text, respond) => {
    vi.stubGlobal('fetch', respond)
    render(<Form />)
    enter('https://maps.example.org/wms')
    fireEvent.click(loadButton())
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it('does not take over an address that is too long', async () => {
    const name = 'x'.repeat(2100)
    await open(wms130({ layers: `<Layer><CRS>EPSG:3857</CRS><Name>${name}</Name><Title>Lang</Title></Layer>` }))
    fireEvent.click(box(/Lang/))
    expect(screen.getByText(/Die Adresse ist zu lang/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Felder ausfüllen', hidden: true })).toBeDisabled()
  })

  it('asks on Enter and drops an answer to a former address', async () => {
    const answers: ((response: Response) => void)[] = []
    vi.stubGlobal('fetch', () => new Promise<Response>(resolve => answers.push(resolve)))
    render(<Form />)
    enter('https://maps.example.org/wms')
    const before = fireEvent.keyDown(screen.getByLabelText('Adresse des Dienstes'), { key: 'Enter' })
    expect(before).toBe(false)
    expect(screen.getByText('Ebenen werden geladen …')).toBeInTheDocument()
    enter('https://maps.example.org/new')
    expect(screen.queryByText('Ebenen werden geladen …')).not.toBeInTheDocument()
    answers[0](new Response(SERVICE))
    fireEvent.click(loadButton())
    answers[1](new Response(wms130({ layers: '<Layer><Name>neu</Name><CRS>EPSG:3857</CRS></Layer>' })))
    await waitFor(() => expect(box(/neu/)).toBeInTheDocument())
    expect(screen.queryByRole('checkbox', { name: /relief/, hidden: true })).not.toBeInTheDocument()
  })
})
