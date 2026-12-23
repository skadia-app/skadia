import '@testing-library/jest-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { emptyLayerForm, type MapLayerForm } from '@/lib/mapLayerForm'
import { imagery, imageryIndex, rectangle } from '@/test/imageryIndex'
import ImageryIndexField from './ImageryIndexField'

// Without a stored section the list is for the one a new map shows, central Germany.
const NEAR = rectangle(5, 45, 15, 55)

const INDEX = imageryIndex(
  imagery('welt', { name: 'Weltkarte', category: 'map' }),
  imagery(
    'luftbild',
    { name: 'Luftbild Beispielland', permission_osm: 'explicit', license_url: 'https://example.org/license' },
    NEAR,
  ),
  imagery('fern', { name: 'Ferne Insel' }, rectangle(-60, -5, -59, -4)),
)

const ONLY_OSM = /gilt möglicherweise nur für OpenStreetMap/

function Form() {
  const [form, setForm] = useState<MapLayerForm>(emptyLayerForm('overlay'))
  return (
    <>
      <ImageryIndexField form={form} onChange={setForm} />
      <button type="button" onClick={() => setForm({ ...form, url_template: 'https://b.example/{z}/{x}/{y}.png' })}>
        Andere Adresse
      </button>
      <output>{JSON.stringify(form)}</output>
    </>
  )
}

const stored = vi.hoisted(() => ({ camera: null as { center: [number, number]; zoom: number } | null }))
vi.mock('@/lib/mapViewport', async original => {
  const actual = await original<typeof import('@/lib/mapViewport')>()
  return {
    ...actual,
    loadViewport: () => stored.camera,
    shownArea: () => (stored.camera ? [-61, -6, -58, -3] : actual.shownArea()),
  }
})

const show = (client = new QueryClient()) =>
  render(
    <QueryClientProvider client={client}>
      <Form />
    </QueryClientProvider>,
  )
const load = () => fireEvent.click(screen.getByRole('button', { name: 'Verzeichnis laden (etwa 7 MB)', hidden: true }))

afterEach(() => {
  stored.camera = null
  onlineManager.setOnline(true)
  vi.unstubAllGlobals()
})

describe('ImageryIndexField', () => {
  it('loads the index only on request and fills the form with an entry', async () => {
    const request = vi.fn(() => Promise.resolve(new Response(INDEX)))
    vi.stubGlobal('fetch', request)
    show()
    expect(request).not.toHaveBeenCalled()
    load()
    expect(screen.getByText('Das Verzeichnis wird geladen …')).toHaveAttribute('role', 'status')
    const list = await screen.findByRole('list', { name: 'Karten', hidden: true })
    expect(screen.getByText('Das Verzeichnis hat 3 nutzbare Karten.')).toHaveAttribute('role', 'status')
    expect(screen.getByRole('group', { name: 'Abdeckung', hidden: true })).toHaveFocus()
    expect(screen.getByText(/^Der Ausschnitt ist die Startansicht/)).toBeInTheDocument()
    const [item, ...others] = within(list).getAllByRole('listitem', { hidden: true })
    expect(others).toEqual([])
    expect(item).toHaveTextContent('Luftbild Beispielland')
    expect(item).toHaveTextContent(ONLY_OSM)
    expect(within(item).getByRole('link', { hidden: true })).toHaveAttribute('href', 'https://example.org/license')

    fireEvent.click(screen.getByRole('button', { name: '„Luftbild Beispielland“ übernehmen', hidden: true }))
    expect(JSON.parse(document.querySelector('output')?.textContent ?? '')).toMatchObject({
      name: 'Luftbild Beispielland',
      role: 'base',
      url_template: 'https://tiles.example.org/luftbild/{z}/{x}/{y}.jpg',
      bounds_west: '5',
    })
    expect(screen.getByText(/^Die Felder sind ausgefüllt/)).toBeInTheDocument()
    // The license stays in view until the form is saved or gets another address.
    const outside = () => screen.getAllByText(ONLY_OSM).filter(element => !element.closest('details'))
    expect(outside()).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Andere Adresse' }))
    expect(outside()).toHaveLength(0)
  })

  it('leaves the focus in the field somebody types in', async () => {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response(INDEX)))
    show()
    load()
    const other = screen.getByRole('button', { name: 'Andere Adresse' })
    other.focus()
    await screen.findByRole('list', { name: 'Karten', hidden: true })
    expect(other).toHaveFocus()
  })

  it('shows the maps of the whole world apart', async () => {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response(INDEX)))
    show()
    load()
    fireEvent.click(await screen.findByRole('radio', { name: 'Weltweit (1)', hidden: true }))
    expect(screen.getByRole('listitem', { hidden: true })).toHaveTextContent(/Weltkarte.*Lizenz unbekannt/)
    expect(screen.queryByText(ONLY_OSM)).toBeNull()
  })

  it('lists the maps for the section the main map showed last and keeps the index for the next form', async () => {
    stored.camera = { center: [-59.5, -4.5], zoom: 8 }
    const request = vi.fn(() => Promise.resolve(new Response(INDEX)))
    vi.stubGlobal('fetch', request)
    const client = new QueryClient()
    const { unmount } = show(client)
    load()
    expect(await screen.findByText('Ferne Insel')).toBeInTheDocument()
    expect(screen.getByText(/^Der Ausschnitt ist der, den die Hauptkarte zuletzt/)).toBeInTheDocument()
    unmount()
    show(client)
    expect(screen.getByText('Ferne Insel')).toBeInTheDocument()
    expect(document.body).toHaveFocus()
    expect(request).toHaveBeenCalledTimes(1)
  })

  it('says at once that there is no network and stops loading with the form', async () => {
    onlineManager.setOnline(false)
    const signals: AbortSignal[] = []
    vi.stubGlobal('fetch', (_: string, { signal }: { signal: AbortSignal }) => {
      signals.push(signal)
      return signals.length === 1 ? Promise.reject(new TypeError('Failed to fetch')) : new Promise(() => {})
    })
    const { unmount } = show()
    load()
    expect(await screen.findByText(/^Das Verzeichnis ist nicht erreichbar/)).toBeInTheDocument()
    load()
    expect(signals[1].aborted).toBe(false)
    unmount()
    await vi.waitFor(() => expect(signals[1].aborted).toBe(true))
  })

  it('leaves the form alone when the index cannot be loaded and can try again', async () => {
    const request = vi
      .fn()
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(new Response(INDEX))
    vi.stubGlobal('fetch', request)
    show()
    const before = document.querySelector('output')?.textContent
    load()
    expect(await screen.findByText(/^Das Verzeichnis ist nicht erreichbar/)).toBeInTheDocument()
    expect(document.querySelector('output')).toHaveTextContent(before ?? '')
    load()
    expect(await screen.findByText('Luftbild Beispielland')).toBeInTheDocument()
  })
})
