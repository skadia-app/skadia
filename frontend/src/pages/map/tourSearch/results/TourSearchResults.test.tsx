import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createRef } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { page, detail } from '@/test/mapSearch'
import { authSession } from '@/lib/authSession'
import { defaultMapFilters } from '@/lib/mapFilterState'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import {
  TourSearchResults,
  type ResultsControls,
  type ResultsReturn,
  type TourSearchResultsProps,
} from './TourSearchResults'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mapFixture() {
  const layers = new Set<string>()
  const sources = new Set<string>()
  const canvas = document.createElement('div')
  canvas.getBoundingClientRect = () => new DOMRect(0, 0, 1200, 800)
  return {
    getCenter: () => ({ lng: 180 }),
    getCanvas: () => canvas,
    fitBounds: vi.fn(),
    getLayer: (id: string) => layers.has(id),
    getSource: (id: string) => sources.has(id),
    addLayer: vi.fn(({ id }) => layers.add(id)),
    removeLayer: vi.fn((id: string) => layers.delete(id)),
    addSource: vi.fn((id: string) => sources.add(id)),
    removeSource: vi.fn((id: string) => sources.delete(id)),
    getLayersOrder: () => Array.from(layers),
    moveLayer: vi.fn(),
    on: vi.fn(),
    off: vi.fn(),
  }
}

// Resolve independently of AbortSignal to exercise late replies as well as aborts.
function mount(overrides: Partial<TourSearchResultsProps> = {}) {
  const calls: {
    body: Record<string, unknown>
    signal: AbortSignal
    respond: (data: unknown, status?: number) => Promise<void>
  }[] = []
  const fetch = vi.fn(
    (_path: string, init: RequestInit) =>
      new Promise<Response>(resolve => {
        calls.push({
          body: JSON.parse(String(init.body)),
          signal: init.signal!,
          respond: async (data, status = 200) => {
            await act(async () => resolve(Response.json(data, { status })))
          },
        })
      }),
  )
  vi.stubGlobal('fetch', fetch)
  const map = mapFixture()
  const ref = createRef<ResultsControls>()
  const props: TourSearchResultsProps = {
    map: map as unknown as MapLibreMap,
    styleVersion: 1,
    area: { center: [12, 42], radius_m: 30 },
    userId: 'one',
    status: 'ready',
    revision: 1,
    teleportThresholdM: 300,
    filters: defaultMapFilters,
    toolbar: <button type="button">Werkzeuge</button>,
    onOpenActivity: vi.fn(),
    ...overrides,
  }
  const ui = render(<TourSearchResults {...props} ref={ref} />)
  function update(patch: Partial<TourSearchResultsProps>) {
    Object.assign(props, patch)
    ui.rerender(<TourSearchResults {...props} ref={ref} />)
  }
  return { calls, fetch, map, ref, update, props }
}

const row = (name: string) => screen.getByRole('button', { name: new RegExp(name) })
const restore: ResultsReturn = {
  teleportThresholdM: 300,
  userId: 'one',
  sessionRevision: authSession.revision,
  anchor: { id: 'Main', offset: -12 },
  selectedId: 'Main',
}

it('waits for filters, sends the area and data predicates only, and drops late responses', async () => {
  const { calls, update, fetch, props } = mount({ status: 'waiting' })
  expect(calls).toHaveLength(0)
  update({ status: 'ready' })
  expect(fetch).toHaveBeenCalledWith(
    '/api/v1/activities/map-search',
    expect.objectContaining({ method: 'POST', cache: 'no-store' }),
  )
  expect(calls[0].body).toEqual({ mode: 'area', area: props.area, filters: { teleport_threshold_m: '300' } })
  update({ styleVersion: 2, filters: { ...defaultMapFilters, opacity: 1, heatmapColor: '#000000' } })
  expect(calls).toHaveLength(1)
  update({ filters: { ...defaultMapFilters, dateTo: '2025-12-01' } })
  expect(calls[0].signal.aborted).toBe(true)
  expect(calls[1].body.filters).toMatchObject({ date_to: '2025-12-01' })
  await calls[1].respond(page(['New']))
  await calls[0].respond(page(['Old']))
  expect(row('New')).toBeVisible()
  expect(screen.queryByText('Old')).toBeNull()
  update({ filters: { ...defaultMapFilters, sportTypes: new Set() } })
  expect(screen.getByText(/Keine Touren/)).toBeVisible()
  expect(screen.queryByText('New')).toBeNull()
  expect(calls).toHaveLength(2)
})

it('shows full totals with zero, missing measurements and elapsed fallback independently of the page', async () => {
  const { calls } = mount()
  await calls[0].respond(page(['Main'], { total: 525, next_offset: 50, incomplete: true }))
  expect(screen.getByText('525 Touren')).toBeVisible()
  expect(screen.getByText('01.01.2025 – 20.03.2026')).toBeVisible()
  expect(screen.getByText('90,0 km')).toBeVisible()
  expect(screen.getByText('2 von 525')).toBeVisible()
  expect(screen.getByText('—')).toBeVisible()
  expect(screen.getByText('0:00')).toBeVisible()
  expect(screen.getByText(/verstrichene Zeit/)).toBeVisible()
  expect(screen.getByText(/Touren können fehlen/)).toBeVisible()
  expect(row('Main')).toHaveTextContent('Treffer bei Wandern')
  expect(row('Main')).toHaveTextContent('0min')
})

it('preserves confirmed pages on retry and replaces the entire window after a conflict', async () => {
  const { calls } = mount({ restore: { ...restore, selectedId: null } })
  expect(calls[0].body.anchor_id).toBe('Main')
  await calls[0].respond(page(['Main'], { offset: 50, total: 125, next_offset: 100 }))
  fireEvent.click(row('Neuere'))
  expect(calls[1].body).toMatchObject({ offset: 0, revision: 'current' })
  expect(calls[1].body).not.toHaveProperty('anchor_id')
  await calls[1].respond(page(['Before'], { total: 125, next_offset: 50 }))
  expect(row('Before').compareDocumentPosition(row('Main')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  fireEvent.click(row('Ältere'))
  expect(calls[2].body).toMatchObject({ offset: 100, revision: 'current' })
  await calls[2].respond({}, 500)
  expect(row('Main')).toBeVisible()
  fireEvent.click(row('Erneut versuchen'))
  await calls[3].respond({}, 409)
  expect(screen.queryByText('Main')).toBeNull()
  expect(calls[4].body).not.toHaveProperty('revision')
  await calls[4].respond(page(['Changed']))
  expect(row('Changed')).toBeVisible()
  expect(screen.queryByText('Before')).toBeNull()
})

it('only highlights checked detail lines, restores a pin after hover and zooms only on request', async () => {
  const { calls, map, ref, update, props } = mount()
  await calls[0].respond(page(['Main', 'Second']))
  fireEvent.click(row('Main'))
  expect(calls[1].body).toEqual({ ...calls[0].body, outing_id: 'Main' })
  expect(map.addSource).not.toHaveBeenCalled()
  await calls[1].respond(detail('Main'))
  expect(map.addSource).toHaveBeenCalledWith(
    expect.anything(),
    expect.objectContaining({
      data: expect.objectContaining({
        geometry: {
          type: 'MultiLineString',
          coordinates: [
            [
              [179, 10],
              [179.5, 11],
            ],
            [
              [180.5, 11],
              [181, 10],
            ],
          ],
        },
      }),
    }),
  )
  update({ styleVersion: 2 })
  expect(calls).toHaveLength(2)
  expect(map.addSource).toHaveBeenCalledTimes(2)
  fireEvent.pointerEnter(row('Second'), { pointerType: 'mouse' })
  expect(calls[1].signal.aborted).toBe(true)
  fireEvent.pointerLeave(row('Second'))
  await waitFor(() => expect(calls).toHaveLength(4))
  expect(calls[2].signal.aborted).toBe(true)
  await calls[2].respond(detail('Second'))
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
  await calls[3].respond(detail('Main'))
  expect(map.fitBounds).not.toHaveBeenCalled()
  const card = within(screen.getByTestId('track-preview-card'))
  fireEvent.click(card.getByText('Auf Track zoomen'))
  expect(map.fitBounds).toHaveBeenCalledWith(
    [179, 10, 181, 11],
    expect.objectContaining({ padding: expect.anything() }),
  )
  fireEvent.click(card.getByText('Aktivität öffnen'))
  expect(props.onOpenActivity).toHaveBeenCalledWith('Main', { ...restore, anchor: null })
  act(() => {
    expect(ref.current?.dismissPreview()).toBe(true)
  })
  expect(row('Main')).toHaveFocus()
  expect(ref.current?.dismissPreview()).toBe(false)
  expect(map.removeSource).toHaveBeenCalledTimes(3)
})

it('uses the effective jump predicate when the stored split limit already applies', async () => {
  const { calls } = mount({ restore: { ...restore, teleportThresholdM: 2000 }, teleportThresholdM: 0 })
  expect(calls[0].body.filters).toEqual({})
  expect(calls[0].body.anchor_id).toBe('Main')
  await calls[0].respond(page(['Main']))
  expect(calls[1].body.outing_id).toBe('Main')
})

it('forgets a pending bookmark after editing and reverting a filter before validation', async () => {
  const { calls, update } = mount({ restore, status: 'waiting', teleportThresholdM: 0 })
  update({ filters: { ...defaultMapFilters, dateTo: '2025-12-01' } })
  update({ filters: defaultMapFilters })
  expect(calls).toHaveLength(0)
  update({ status: 'ready', teleportThresholdM: 300 })
  expect(calls[0].body.anchor_id).toBeUndefined()
  await calls[0].respond(page(['Main']))
  expect(calls).toHaveLength(1)
})

it('preserves the bookmark through waiting and discards stale results on revision or account changes', async () => {
  const { calls, update, map } = mount({ restore })
  await calls[0].respond(page(['Main']))
  await calls[1].respond(detail('Main'))
  update({ status: 'waiting' })
  expect(screen.queryByText('Main')).toBeNull()
  expect(map.removeSource).toHaveBeenCalled()
  update({ status: 'ready' })
  expect(calls[2].body.anchor_id).toBe('Main')
  expect(screen.queryByText('Main')).toBeNull()
  await calls[2].respond(page(['Main']))
  expect(calls[3].body.outing_id).toBe('Main')
  update({ revision: 2 })
  expect(calls[3].signal.aborted).toBe(true)
  expect(screen.queryByText('Main')).toBeNull()
  await calls[3].respond(detail('Main'))
  expect(map.addSource).toHaveBeenCalledTimes(1)
  update({ userId: 'two' })
  expect(calls[4].signal.aborted).toBe(true)
  expect(calls).toHaveLength(5)
  expect(screen.queryByText('Werkzeuge')).toBeNull()
  await calls[4].respond(page(['Main']))
  expect(screen.queryByText('Main')).toBeNull()
})

it('rechecks an off-page pin, then drops a vanished outing and reloads the anchor', async () => {
  const { calls, map } = mount({ restore: { ...restore, selectedId: 'Outside' } })
  await calls[0].respond(page(['Main'], { total: 61, next_offset: 50 }))
  expect(calls[1].body.anchor_id).toBe('Outside')
  await calls[1].respond(page(['Outside'], { total: 61, offset: 50 }))
  expect(calls[2].body.outing_id).toBe('Outside')
  await calls[2].respond({}, 404)
  expect(calls[3].body.anchor_id).toBe('Main')
  await calls[3].respond(page(['Main']))
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
  expect(map.addSource).not.toHaveBeenCalled()
  expect(calls).toHaveLength(4)
})

it.each(['hover', 'focus'])('fits the track above a temporary %s preview on a narrow screen', async mode => {
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  const onZoom = vi.fn()
  const { calls, map, ref } = mount({ onZoom })
  map.getCanvas().getBoundingClientRect = () => new DOMRect(10, 20, 380, 800)
  await calls[0].respond(page(['Main']))
  const panel = screen.getByRole('region')
  panel.getBoundingClientRect = () => new DOMRect(10, 436, 380, 384)
  if (mode === 'hover') fireEvent.pointerEnter(row('Main'), { pointerType: 'mouse' })
  else act(() => row('Main').focus())
  await calls[1].respond(detail('Main'))
  const card = screen.getByTestId('track-preview-card')
  const preview = card.closest<HTMLElement>('[tabindex="-1"]')!
  preview.getBoundingClientRect = () => new DOMRect(10, 260, 380, 240)
  fireEvent.click(within(card).getByText('Auf Track zoomen'))
  expect(onZoom).toHaveBeenCalledWith(expect.anything(), { top: 24, bottom: 584, left: 24, right: 24 })

  fireEvent.click(row('Gefundene Touren'))
  panel.getBoundingClientRect = () => new DOMRect(10, 770, 380, 50)
  expect(ref.current?.padding()?.bottom).toBe(74)
})

it('allows retry and returning from a failed preview on a narrow screen', async () => {
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  const { calls } = mount()
  await calls[0].respond({}, 500)
  expect(screen.queryByText(/Keine Touren/)).toBeNull()
  fireEvent.click(row('Erneut versuchen'))
  await calls[1].respond(page(['Main']))
  fireEvent.click(row('Main'))
  await calls[2].respond({}, 500)
  fireEvent.click(row('Zurück zur Liste'))
  expect(row('Main')).toHaveFocus()
  fireEvent.click(row('Gefundene Touren'))
  expect(screen.queryByRole('button', { name: /Main/ })).toBeNull()
  fireEvent.click(row('Gefundene Touren'))
  expect(row('Main')).toBeVisible()
})

it('restores a signed scroll offset and passes the current first visible row to navigation', async () => {
  const rect = HTMLElement.prototype.getBoundingClientRect
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    if (this.firstElementChild?.nextElementSibling?.hasAttribute('data-outings')) return new DOMRect(0, 100, 300, 120)
    if (this.dataset.outing) {
      const offset = this.parentElement!.parentElement!.scrollTop
      return new DOMRect(0, (this.dataset.outing === 'Main' ? 260 : 180) - offset, 300, 80)
    }
    return rect.call(this)
  })
  const { calls, props } = mount({ restore })
  await calls[0].respond(page(['First', 'Main']))
  const list = row('Main').parentElement!.parentElement!
  expect(list.scrollTop).toBe(172)
  list.scrollTop = 87
  fireEvent.scroll(list)
  await calls[1].respond(detail('Main'))
  fireEvent.click(screen.getByText('Aktivität öffnen'))
  expect(props.onOpenActivity).toHaveBeenCalledWith('Main', { ...restore, anchor: { id: 'First', offset: -7 } })
})

it('uses the committed polygon, previews keyboard focus and clears selection when the area changes', async () => {
  const polygon: [number, number][] = [
    [1, 1],
    [1, 2],
    [2, 2],
  ]
  const { calls, update, map } = mount({ area: { polygon } })
  expect(calls[0].body.area).toEqual({ polygon })
  await calls[0].respond(page(['Main', 'Second']))
  fireEvent.focus(row('Main'))
  expect(row('Main')).toHaveAttribute('aria-pressed', 'false')
  fireEvent.blur(row('Main'))
  expect(calls[1].signal.aborted).toBe(true)
  fireEvent.focus(row('Second'))
  fireEvent.click(row('Second'), { detail: 0 })
  expect(row('Second')).toHaveAttribute('aria-pressed', 'true')
  await calls[2].respond(detail('Second'))
  update({ area: { center: [10, 20], radius_m: 55 } })
  expect(map.removeSource).toHaveBeenCalledTimes(1)
  expect(calls[3].body.area).toEqual({ center: [10, 20], radius_m: 55 })
  await calls[3].respond(page([]))
  expect(screen.queryByText('Second')).toBeNull()
  expect(screen.getByText(/Keine Touren/)).toBeVisible()
  expect(screen.queryByText('90,0 km')).toBeNull()
})

it('uses each endpoint’s own activity date in totals across local midnight', async () => {
  const { calls } = mount()
  const data = page(['Latest', 'Earliest'])
  const first = { started_at: '2026-04-04T23:30:00Z', timezone: 'Europe/Berlin' }
  const last = { started_at: '2026-04-07T01:00:00Z', timezone: 'America/New_York' }
  Object.assign(data.items[1], first)
  Object.assign(data.items[0], last)
  Object.assign(data.totals, {
    first_started_at: first.started_at,
    first_timezone: first.timezone,
    last_started_at: last.started_at,
    last_timezone: last.timezone,
  })
  await calls[0].respond(data)
  expect(row('Earliest')).toHaveTextContent('05.04.2026')
  expect(row('Latest')).toHaveTextContent('06.04.2026')
  expect(screen.getByText('05.04.2026 – 06.04.2026')).toBeVisible()
})

it.each(['hover', 'focus'])('dismisses the %s preview before the pin and only bookmarks the pin', async mode => {
  const { calls, props, ref } = mount()
  await calls[0].respond(page(['Main', 'Second']))
  fireEvent.click(row('Main'))
  if (mode === 'hover') fireEvent.pointerEnter(row('Second'), { pointerType: 'mouse' })
  else act(() => row('Second').focus())
  await calls[2].respond(detail('Second'))
  fireEvent.click(screen.getByText('Aktivität öffnen'))
  expect(props.onOpenActivity).toHaveBeenCalledWith('Second', { ...restore, anchor: null })
  if (mode === 'hover') fireEvent.click(row('Zurück zur Liste'))
  else
    act(() => {
      expect(ref.current?.dismissPreview()).toBe(true)
    })
  expect(row('Second')).toHaveFocus()
  expect(row('Main')).toHaveAttribute('aria-pressed', 'true')
  expect(calls[3].body.outing_id).toBe('Main')
  act(() => {
    expect(ref.current?.dismissPreview()).toBe(true)
  })
  expect(row('Main')).toHaveFocus()
  expect(row('Main')).toHaveAttribute('aria-pressed', 'false')
  expect(ref.current?.dismissPreview()).toBe(false)
})
