import { act, waitFor } from '@testing-library/react'
import type { QueryClient } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import * as settings from '@/api/settings'
import { buildHeatmapTileUrl } from '@/lib/mapHeatmap'

interface HeatmapFixture {
  client: QueryClient
  userId: string
  sourceCalls: readonly [string, unknown][]
}

const queryKey = ['heatmap-settings']
const saved = {
  teleport_filter_map: true,
  teleport_filter_activity: false,
  teleport_threshold_m: 300,
  sampling_interval_m: 50,
}

export function testHeatmapLoads(open: () => HeatmapFixture | Promise<HeatmapFixture>) {
  it.each(['slow', 'failed'])('loads the heatmap once per address after a %s settings request', async first => {
    let finish!: (value: settings.HeatmapSettings) => void
    let fail!: (error: Error) => void
    const pending = new Promise<settings.HeatmapSettings>((resolve, reject) => {
      finish = resolve
      fail = reject
    })
    const get = vi.spyOn(settings, 'getHeatmapSettings').mockReturnValue(pending)
    try {
      const { client, userId, sourceCalls } = await open()
      function urls() {
        return sourceCalls.filter(([id]) => id === 'heatmap').map(([, spec]) => (spec as { tiles: string[] }).tiles[0])
      }
      expect(urls()).toEqual([])
      expect(get).toHaveBeenCalledTimes(1)
      if (first === 'slow') finish(saved)
      else fail(new Error('unavailable'))

      const initial = first === 'slow' ? buildHeatmapTileUrl(userId, 300) : buildHeatmapTileUrl(userId)
      await waitFor(() => expect(urls()).toEqual([initial]))
      expect(new URL(initial).searchParams.get('teleport_threshold_m')).toBe(first === 'slow' ? '300' : null)

      let recover!: (value: settings.HeatmapSettings) => void
      get.mockReturnValueOnce(
        new Promise(resolve => {
          recover = resolve
        }),
      )
      const request = client.refetchQueries({ queryKey })
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 0))
      })
      expect(urls()).toEqual([initial])
      const next = { ...saved, teleport_threshold_m: 750 }
      recover(next)
      await request
      const changed = [initial, buildHeatmapTileUrl(userId, 750)]
      await waitFor(() => expect(urls()).toEqual(changed))
      expect(new URL(changed[1]).searchParams.get('teleport_threshold_m')).toBe('750')

      for (const result of [next, { ...next, sampling_interval_m: 10 }, null]) {
        if (result) get.mockResolvedValueOnce(result)
        else get.mockRejectedValueOnce(new Error('unavailable again'))
        await act(async () => {
          await client.refetchQueries({ queryKey })
          await new Promise(resolve => setTimeout(resolve, 0))
        })
        expect(urls()).toEqual(changed)
      }
    } finally {
      get.mockRestore()
    }
  })
}
