import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { fetchAvalancheStatus } from '@/api/geoNotices'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { avalancheRegionAt, hitOtherThanRegion } from './mapHitTest'
import type { MapRef } from './mapRef'
import { useAvalancheReports } from './useAvalancheReports'
import { useNoticeLayers } from './useNoticeLayers'

vi.mock('@/api/geoNotices', () => ({ fetchAvalancheStatus: vi.fn() }))
const layer = vi.hoisted(() => ({ enabled: true }))
vi.mock('@/hooks/useSystemLayerVisibility', () => ({
  useSystemLayerVisibility: () => ({ visibility: () => layer }),
}))
vi.mock('./mapHitTest', () => ({ avalancheRegionAt: vi.fn(), hitOtherThanRegion: vi.fn() }))
vi.mock('./useNoticeLayers', () => ({ useNoticeLayers: vi.fn() }))

const NOW = Date.parse('2030-01-10T16:05:00Z')

const statusUntil = (until: string) =>
  vi.mocked(fetchAvalancheStatus).mockResolvedValue({
    server_time: new Date(NOW).toISOString(),
    tile_state: 'a',
    sources: [],
    services: [
      {
        id: 'XX',
        source: 's',
        name: 'North',
        url: 'https://example.test',
        until,
        last_success: until,
        stale: false,
        unknown_regions: 0,
      },
    ],
  })

function setUp(props: { clickable?: boolean; cardOpen?: boolean } = {}) {
  const container = document.createElement('div')
  const listeners = new Map<string, (event: unknown) => void>()
  const map = {
    getContainer: () => container,
    on: (type: string, listener: (event: unknown) => void) => listeners.set(type, listener),
    off: (type: string) => listeners.delete(type),
  }
  const mapRef = { current: map } as unknown as MapRef
  const hook = renderHook(
    (more: typeof props) =>
      useAvalancheReports({
        mapRef,
        styleVersion: 1,
        overlayState: { showAvalancheReports: true } as MapOverlayState,
        applyOrderRef: { current: [] } as never,
        clickable: true,
        tracks: true,
        cardOpen: false,
        ...more,
      }),
    {
      initialProps: props,
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
      ),
    },
  )
  const click = (detail = 1) =>
    act(() => {
      container.dispatchEvent(new Event('pointerdown'))
      listeners.get('click')?.({ point: { x: 3, y: 4 }, originalEvent: { detail } })
    })
  const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
  const selected = () => hook.result.current.selection
  return { ...hook, container, listeners, click, wait, selected }
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW })
  vi.mocked(fetchAvalancheStatus).mockReset()
  statusUntil('2030-01-11T16:00:00Z')
  vi.mocked(avalancheRegionAt).mockReturnValue('XX-01')
  vi.mocked(hitOtherThanRegion).mockReturnValue(false)
})
afterEach(() => vi.useRealTimers())

it('opens the region of a click, once it is no double click', async () => {
  const { click, wait, selected } = setUp()
  click()
  expect(selected()).toBeNull()
  await wait(400)
  expect(selected()).toEqual({ region: 'XX-01', point: { x: 3, y: 4 } })
})

it('opens nothing with a double click, also with a slow one', async () => {
  const { click, wait, selected } = setUp()
  click()
  await wait(100)
  click(2)
  await wait(400)
  expect(selected()).toBeNull()
  click()
  await wait(400)
  click(2)
  await wait(400)
  expect(selected()).toBeNull()
})

it('opens nothing when the map moves right after the click', async () => {
  const { click, wait, selected, listeners } = setUp()
  click()
  act(() => listeners.get('movestart')?.({}))
  await wait(400)
  expect(selected()).toBeNull()
})

it('leaves the click to something else there, and closes', async () => {
  const { click, wait, selected } = setUp()
  click()
  await wait(400)
  vi.mocked(hitOtherThanRegion).mockReturnValue(true)
  click()
  expect(selected()).toBeNull()
  await wait(400)
  expect(selected()).toBeNull()
})

it('opens nothing with the click that closes other details or a popup', async () => {
  const { click, wait, selected, rerender, container } = setUp({ cardOpen: true })
  click()
  await wait(400)
  expect(selected()).toBeNull()

  rerender({ cardOpen: false })
  const popup = document.createElement('div')
  popup.className = 'maplibregl-popup'
  container.append(popup)
  click()
  await wait(400)
  expect(selected()).toBeNull()

  popup.remove()
  click()
  await wait(400)
  expect(selected()).not.toBeNull()
})

it('does not listen while a tool needs the clicks, and closes', async () => {
  const { click, wait, selected, rerender, listeners } = setUp()
  click()
  await wait(400)
  expect(selected()).not.toBeNull()
  rerender({ clickable: false })
  expect(selected()).toBeNull()
  expect(listeners.size).toBe(0)
})

it('shows and asks for nothing when an admin has hidden the layer', async () => {
  layer.enabled = false
  try {
    const { wait, listeners } = setUp()
    await wait(0)
    expect(vi.mocked(useNoticeLayers).mock.lastCall?.[1].shown).toBe(false)
    expect(fetchAvalancheStatus).not.toHaveBeenCalled()
    expect(listeners.size).toBe(0)
  } finally {
    layer.enabled = true
  }
})

it.each([
  ['soon while a report has just ended', '2030-01-10T16:00:00Z', 2],
  ['as usual while one applies', '2030-01-11T16:00:00Z', 1],
  ['as usual when the last one is long over', '2030-01-09T16:00:00Z', 1],
])('asks for the state again %s', async (_, until, times) => {
  statusUntil(until)
  const { wait } = setUp()
  await wait(0)
  expect(fetchAvalancheStatus).toHaveBeenCalledTimes(1)
  await wait(3 * 60_000)
  expect(fetchAvalancheStatus).toHaveBeenCalledTimes(times)
})
