import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Map as MapLibreMap } from 'maplibre-gl'
import { retryTiles } from './tileRetry'

const OWN_TILE = `${window.location.origin}/api/v1/map-layers/7/tiles/3/4/2?tv=abc`

function setup() {
  const listeners: Record<string, (event?: object) => unknown> = {}
  const map = {
    on: (type: string, listener: (event?: object) => unknown) => {
      listeners[type] = listener
    },
    getSource: vi.fn((): object | undefined => ({ type: 'raster' })),
    // Like the library, which takes every tile it asks for again for an old one.
    refreshTiles: vi.fn((_: string, [{ z }]: { z: number }[]) => {
      for (const shown of tiles) if (shown.tileID.canonical.z === z) shown.state = 'expired'
    }),
  }
  const tiles: ReturnType<typeof newTile>[] = []
  const newTile = (z = 3) => ({ state: 'errored', uses: 1, tileID: { canonical: { z, x: 4, y: 2 } } })
  retryTiles(map as unknown as MapLibreMap)
  const tile = newTile()
  const fail = ({ status = 504, url = OWN_TILE, body = { retry_after: 5 } as unknown, on = tile } = {}) => {
    tiles.push(on)
    return listeners.error({
      error: Object.assign(new Error('AJAXError'), { status, url, body: new Blob([JSON.stringify(body)]) }),
      sourceId: 'instance-home',
      tile: on,
    })
  }
  return { map, tile, newTile, fail, listeners }
}

describe('retryTiles', () => {
  const log = vi.spyOn(console, 'error')

  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(Math, 'random').mockReturnValue(0.5)
    log.mockReset().mockImplementation(() => {})
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it.each([429, 504])('requests the tile once more after the named time (status %i)', async status => {
    const { map, tile, newTile, fail } = setup()
    await fail({ status })
    // One more second spreads the tiles of the map.
    vi.advanceTimersByTime(5_999)
    expect(map.refreshTiles).not.toHaveBeenCalled()
    vi.advanceTimersByTime(1)
    expect(map.refreshTiles).toHaveBeenCalledExactlyOnceWith('instance-home', [tile.tileID.canonical])

    tile.state = 'errored'
    await fail({ status })
    vi.runAllTimers()
    expect(map.refreshTiles).toHaveBeenCalledOnce()

    // Every tile has its own attempt.
    await fail({ status, on: newTile() })
    vi.runAllTimers()
    expect(map.refreshTiles).toHaveBeenCalledTimes(2)
  })

  it('keeps the map from drawing requested tiles, which have no image', async () => {
    const { tile, newTile, fail } = setup()
    const [sameTile, other] = [newTile(), newTile(4)]
    await fail()
    await fail({ status: 502, on: sameTile })
    await fail({ status: 502, on: other })
    vi.runAllTimers()
    expect([tile, sameTile, other].map(({ state }) => state)).toEqual(['loading', 'loading', 'errored'])
  })

  // The map library would never request a vector tile in the state `loading`.
  it('leaves the state of vector tiles alone', async () => {
    const { map, tile, fail } = setup()
    map.getSource.mockReturnValue({ type: 'vector' })
    await fail({ status: 429 })
    vi.runAllTimers()
    expect(tile.state).toBe('expired')
  })

  it.each([
    { status: 502 },
    { status: 404 },
    { url: 'https://tiles.example.org/api/v1/map-layers/7/tiles/3/4/2' },
    { body: {} },
    { body: null },
    { body: { retry_after: 3600 } },
    { body: { retry_after: '5' } },
  ])('leaves other failures alone (%o)', async failure => {
    const { map, fail } = setup()
    await fail(failure)
    vi.runAllTimers()
    expect(map.refreshTiles).not.toHaveBeenCalled()
  })

  it('still reports every error of the map', async () => {
    const { map, listeners } = setup()
    const error = new Error('style is broken')
    await listeners.error({ error })
    expect(log).toHaveBeenCalledExactlyOnceWith(error)
    expect(map.refreshTiles).not.toHaveBeenCalled()
  })

  it('does nothing for a tile that has loaded or a tile or source that is gone', async () => {
    const { map, tile, newTile, fail } = setup()
    const removed = newTile()
    await fail()
    await fail({ on: removed })
    tile.state = 'loaded'
    removed.uses = 0
    vi.runAllTimers()
    await fail({ on: newTile() })
    map.getSource.mockReturnValue(undefined)
    vi.runAllTimers()
    expect(map.refreshTiles).not.toHaveBeenCalled()
  })

  it('stops with the map', async () => {
    const { map, newTile, fail, listeners } = setup()
    await fail()
    const late = fail({ on: newTile() })
    listeners.remove()
    await late
    vi.runAllTimers()
    expect(map.refreshTiles).not.toHaveBeenCalled()
  })
})
