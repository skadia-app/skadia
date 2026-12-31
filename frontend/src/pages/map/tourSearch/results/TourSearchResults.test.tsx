import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createRef } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { page, detail, passage, passagePage } from '@/test/mapSearch'
import { authSession } from '@/lib/authSession'
import { defaultMapFilters } from '@/lib/mapFilterState'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { PassageOrdering } from '../passages/PassageSearch'
import {
  TourSearchResults,
  type ResultsControls,
  type ResultsReturn,
  type TourSearchResultsProps,
} from './TourSearchResults'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

afterEach(() => {
  cleanup()
  vi.useRealTimers()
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
            await act(async () =>
              resolve(
                Response.json(data, {
                  status,
                  headers: { 'Content-Type': status >= 400 ? 'application/problem+json' : 'application/json' },
                }),
              ),
            )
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
    target: { mode: 'area', area: { center: [12, 42], radius_m: 30 } },
    userId: 'one',
    status: 'ready',
    revision: 1,
    teleportThresholdM: 300,
    filters: defaultMapFilters,
    toolbar: () => <button type="button">Werkzeuge</button>,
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
  expect(calls[0].body).toEqual({ ...props.target, filters: { teleport_threshold_m: '300' } })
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
  const { calls, update, map } = mount({ target: { mode: 'area', area: { polygon } } })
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
  update({ target: { mode: 'area', area: { center: [10, 20], radius_m: 55 } } })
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

const connection = {
  mode: 'passages' as const,
  controls: [12, 13].map(lng => ({ center: [lng, 42] as [number, number], radius_m: 30 })),
  direction: 'forward' as const,
  sort: 'date' as const,
  order: 'desc' as const,
}

const ordering: TourSearchResultsProps['toolbar'] = counts => (
  <PassageOrdering state={{ ...connection, active: true, controls: [] }} update={vi.fn()} counts={counts} />
)

it('keeps both counts through paging, sorting and direction changes, including an empty list', async () => {
  const { calls, update } = mount({ target: connection, toolbar: ordering })
  const counts = { forward: 2, reverse: 0 }
  const check = () => {
    expect(row('A → B 2')).toBeVisible()
    expect(row('B → A 0')).toBeVisible()
  }
  await calls[0].respond(passagePage([passage(1)], { total: 2, limit: 1, next_offset: 1, counts }))
  check()
  fireEvent.click(row('Weitere Durchfahrten'))
  await calls[1].respond(passagePage([passage(2)], { total: 2, limit: 1, offset: 1, counts }))
  check()
  update({ target: { ...connection, sort: 'duration' } })
  check()
  await calls[2].respond(passagePage([passage(2), passage(1)], { counts }))
  update({ target: { ...connection, direction: 'reverse' } })
  check()
  await calls[3].respond(passagePage([], { counts }))
  expect(screen.getByText(/Keine Durchfahrten/)).toBeVisible()
  check()
})

it('reports zero in both directions locally only for a complete search without sports', async () => {
  const { calls, update } = mount({ target: connection, toolbar: ordering })
  await calls[0].respond(passagePage([passage(1)]))
  update({ filters: { ...defaultMapFilters, sportTypes: new Set() } })
  expect(screen.getByText(/Keine Durchfahrten/)).toBeVisible()
  expect(row('A → B 0')).toBeVisible()
  expect(row('B → A 0')).toBeVisible()
  update({ target: { ...connection, controls: connection.controls.slice(0, 1) } })
  expect(row('^A → B$')).toBeVisible()
  expect(row('^B → A$')).toBeVisible()
  expect(calls).toHaveLength(1)
})

it.each([
  [422, 'map_passages_limit', 'Eine einzelne sehr lange Aufzeichnung'],
  [504, 'map_passages_timeout', 'Zeitlimit'],
  [500, 'server_error', 'Durchfahrten konnten nicht geladen werden.'],
  [504, 'gateway_error', 'Durchfahrten konnten nicht geladen werden.'],
] as const)('explains passage failure %s (%s) and offers retry', async (status, code, message) => {
  const { calls } = mount({ target: connection })
  await calls[0].respond({ code }, status)
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(message)
  if (code.startsWith('map_passages_')) expect(alert).toHaveTextContent('Filter')
  else expect(alert).not.toHaveTextContent('Filter')
  fireEvent.click(row('Erneut versuchen'))
  await calls[1].respond(passagePage([passage(1)]))
  fireEvent.click(row('Durchfahrt 1'))
  await calls[2].respond({ code }, status)
  expect(screen.getByRole('alert')).toHaveTextContent(message)
})

it('clears filter advice after a network failure on retry', async () => {
  const { calls, fetch } = mount({ target: connection })
  await calls[0].respond({ code: 'map_passages_limit' }, 422)
  expect(screen.getByRole('alert')).toHaveTextContent('Filter')
  fetch.mockRejectedValueOnce(new TypeError('Network failure'))
  fireEvent.click(row('Erneut versuchen'))
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent('Durchfahrten konnten nicht geladen werden.')
  expect(alert).not.toHaveTextContent('Filter')
})

it('keeps confirmed counts during a page retry until a conflict invalidates the list', async () => {
  const { calls } = mount({ target: connection, toolbar: ordering })
  await calls[0].respond(passagePage([passage(1)], { total: 2, limit: 1, next_offset: 1 }))
  fireEvent.click(row('Weitere Durchfahrten'))
  expect(row('A → B 2')).toBeVisible()
  await calls[1].respond({ code: 'map_passages_timeout' }, 504)
  expect(screen.getByRole('alert')).toHaveTextContent('Zeitlimit')
  expect(row('Durchfahrt 1')).toBeVisible()
  expect(row('A → B 2')).toBeVisible()
  expect(row('B → A 0')).toBeVisible()
  fireEvent.click(row('Erneut versuchen'))
  expect(row('A → B 2')).toBeVisible()
  expect(row('B → A 0')).toBeVisible()
  await calls[2].respond({}, 409)
  expect(row('^A → B$')).toBeVisible()
  expect(row('^B → A$')).toBeVisible()
  await calls[3].respond(passagePage([passage(1)]))
  expect(row('A → B 1')).toBeVisible()
})

it('discards counts on filter, control, revision and account changes and ignores superseded replies', async () => {
  const { calls, update } = mount({ target: connection, toolbar: ordering })
  const empty = () => {
    expect(row('^A → B$')).toBeVisible()
    expect(row('^B → A$')).toBeVisible()
  }
  const original = passagePage([passage(1)], { counts: { forward: 1, reverse: 3 } })
  await calls[0].respond(original)
  expect(row('B → A 3')).toBeVisible()
  update({ filters: { ...defaultMapFilters, dateTo: '2025-12-01' } })
  empty()
  await calls[1].respond(passagePage([]))
  expect(row('A → B 0')).toBeVisible()
  const adjusted = { ...connection, controls: connection.controls.map(c => ({ ...c, radius_m: 45 })) }
  update({ target: adjusted })
  empty()
  update({ revision: 2 })
  await calls[3].respond(original)
  await calls[2].respond(passagePage([]))
  expect(row('B → A 3')).toBeVisible()
  update({ revision: 3 })
  empty()
  await calls[4].respond(original)
  update({ target: { ...adjusted, sort: 'distance' } })
  await calls[5].respond({}, 500)
  empty()
  fireEvent.click(row('Erneut versuchen'))
  update({ userId: 'two' })
  await calls[6].respond(original)
  expect(screen.queryByRole('button', { name: /B → A/ })).toBeNull()
})

it('uses passage identity for paging and preview but opens the full trip', async () => {
  const { calls, map, props, update } = mount({ target: connection })
  const a = passage(1),
    b = passage(2)
  expect(calls[0].body).toEqual({ ...connection, filters: { teleport_threshold_m: '300' } })
  await calls[0].respond(passagePage([b], { total: 2, limit: 1, next_offset: 1 }))
  expect(row('Durchfahrt 2')).toHaveTextContent('21.03.2026')
  expect(row('Durchfahrt 2')).toHaveTextContent('00:02:30')
  expect(row('Durchfahrt 2')).toHaveTextContent('1:15')
  expect(row('Durchfahrt 2')).toHaveTextContent('456 m')
  expect(row('Durchfahrt 2')).toHaveTextContent('0 m')
  fireEvent.click(row('Weitere Durchfahrten'))
  expect(calls[1].body).toEqual({ ...calls[0].body, offset: 1, revision: 'checked' })
  await calls[1].respond(passagePage([a], { total: 2, limit: 1, offset: 1 }))
  expect(row('Durchfahrt 1')).toHaveTextContent(/Distanz—.*Aufstieg—/)
  fireEvent.click(row('Durchfahrt 2'))
  expect(calls[2].body).toEqual({
    ...calls[0].body,
    passage_id: b.id,
    outing_id: b.outing_id,
    passage_revision: b.passage_revision,
  })
  await calls[2].respond(detail(b.id))
  expect(map.fitBounds).not.toHaveBeenCalled()
  fireEvent.click(row('Abschnitt zeigen'))
  expect(map.fitBounds).toHaveBeenCalledOnce()
  fireEvent.click(row('Aktivität öffnen'))
  expect(props.onOpenActivity).toHaveBeenCalledWith(b.outing_id, expect.objectContaining({ selectedId: b.id }))
  update({ target: { ...connection, direction: 'reverse' } })
  expect(map.removeSource).toHaveBeenCalledOnce()
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
  expect(calls[3].body).toEqual({ ...calls[0].body, direction: 'reverse' })
  await calls[3].respond(passagePage([]))
  expect(screen.getByText(/Keine Durchfahrten/)).toBeVisible()
})

it('never substitutes the first passage of the same trip for a missing second passage', async () => {
  const { calls, map } = mount({
    target: connection,
    restore: { ...restore, anchor: { id: passage(2).id, offset: -7 }, selectedId: passage(2).id },
  })
  expect(calls[0].body.anchor_id).toBe(passage(2).id)
  await calls[0].respond(passagePage([passage(1)]))
  expect(row('Durchfahrt 1')).toHaveAttribute('aria-pressed', 'false')
  expect(calls).toHaveLength(1)
  expect(map.addSource).not.toHaveBeenCalled()
})

it('starts a new sort at the top and rechecks the pin without letting stale details through', async () => {
  const a = passage(1),
    b = passage(2)
  const { calls, map, update } = mount({
    target: connection,
    restore: { ...restore, anchor: { id: a.id, offset: -9 }, selectedId: b.id },
  })
  await calls[0].respond(passagePage([a, b]))
  expect(calls[1].body.passage_id).toBe(b.id)
  update({ target: { ...connection, sort: 'duration', order: 'asc' } })
  expect(calls[1].signal.aborted).toBe(true)
  expect(calls[2].body.anchor_id).toBeUndefined()
  await calls[1].respond(detail(b.id))
  expect(map.addSource).not.toHaveBeenCalled()
  await calls[2].respond(passagePage([b, a]))
  expect(calls[3].body).toEqual({
    ...calls[2].body,
    passage_id: b.id,
    outing_id: b.outing_id,
    passage_revision: b.passage_revision,
  })
  await calls[3].respond(detail(b.id))
  expect(map.addSource).toHaveBeenCalledOnce()
})

it.each(['hover', 'focus'])('delays temporary passage %s, cancels it and pins immediately', async mode => {
  const { calls, map } = mount({ target: connection })
  const a = passage(1)
  await calls[0].respond(passagePage([a, passage(2)]))
  vi.useFakeTimers()
  const first = row('Durchfahrt 1')
  const second = row('Durchfahrt 2')
  const enter = (item: HTMLElement) =>
    mode === 'hover' ? fireEvent.pointerEnter(item, { pointerType: 'mouse' }) : fireEvent.focus(item)
  enter(first)
  act(() => vi.advanceTimersByTime(80))
  if (mode === 'hover') fireEvent.pointerLeave(first)
  else fireEvent.blur(first)
  act(() => vi.advanceTimersByTime(300))
  expect(calls).toHaveLength(1)
  enter(first)
  act(() => vi.advanceTimersByTime(300))
  expect(calls[1].body.passage_id).toBe(a.id)
  if (mode === 'hover') fireEvent.pointerLeave(first)
  else fireEvent.blur(first)
  enter(second)
  expect(calls[1].signal.aborted).toBe(true)
  fireEvent.click(second)
  expect(calls[2].body.passage_id).toBe(passage(2).id)
  act(() => vi.advanceTimersByTime(300))
  vi.useRealTimers()
  await calls[1].respond(detail(a.id))
  expect(map.addSource).not.toHaveBeenCalled()
  expect(calls).toHaveLength(3)
})

it.each([404, 409])('rechecks the anchored passage and its zoom against a changed row after %i', async status => {
  const a = passage(1)
  const b = passage(2)
  const { calls, map, props } = mount({
    target: connection,
    toolbar: ordering,
    restore: { ...restore, anchor: { id: a.id, offset: -9 }, selectedId: b.id },
  })
  await calls[0].respond(passagePage([a, b]))
  await calls[1].respond(status === 409 ? { code: 'map_search_changed' } : {}, status)
  expect(calls[2].body.anchor_id).toBe(a.id)
  expect(row('^A → B$')).toBeVisible()
  expect(screen.queryByText('456 m')).toBeNull()
  const updated = {
    ...b,
    distance_m: 890,
    outing_id: '00000000-0000-4000-8000-000000000002',
    passage_revision: 'f'.repeat(64),
  }
  await calls[2].respond(passagePage([a, updated], { revision: 'new' }))
  expect(calls[3].body).toMatchObject({
    passage_id: b.id,
    outing_id: updated.outing_id,
    passage_revision: updated.passage_revision,
  })
  expect(screen.queryByText('Abschnitt zeigen')).toBeNull()
  expect(map.addSource).not.toHaveBeenCalled()
  await calls[3].respond({
    ...detail(b.id),
    lines: [
      {
        track_id: 'new',
        geometry: {
          type: 'LineString',
          coordinates: [
            [11, 42],
            [12, 43],
          ],
        },
      },
    ],
  })
  const card = within(screen.getByTestId('track-preview-card'))
  expect(card.getByText('890 m')).toBeVisible()
  fireEvent.click(card.getByText('Abschnitt zeigen'))
  expect(map.fitBounds).toHaveBeenCalledWith([11, 42, 12, 43], expect.anything())
  fireEvent.click(card.getByText('Aktivität öffnen'))
  expect(props.onOpenActivity).toHaveBeenCalledWith(updated.outing_id, expect.objectContaining({ selectedId: b.id }))
})

it('stops automatic retries if the same pin keeps changing', async () => {
  const { calls, map } = mount({ target: connection })
  const data = passagePage([passage(1)])
  await calls[0].respond(data)
  fireEvent.click(row('Durchfahrt 1'))
  await calls[1].respond({ code: 'map_search_changed' }, 409)
  await calls[2].respond(data)
  await calls[3].respond({}, 404)
  await calls[4].respond(data)
  expect(calls).toHaveLength(5)
  expect(row('Durchfahrt 1')).toHaveAttribute('aria-pressed', 'false')
  expect(map.addSource).not.toHaveBeenCalled()
})

it('never sends a passage detail without a valid row revision', async () => {
  const { calls } = mount({ target: connection })
  await calls[0].respond(passagePage([{ ...passage(1), passage_revision: 'A'.repeat(64) }]))
  fireEvent.click(row('Durchfahrt 1'))
  await screen.findByText('Erneut versuchen')
  expect(calls).toHaveLength(1)
})
