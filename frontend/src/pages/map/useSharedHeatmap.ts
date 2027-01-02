import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchSharedMapSummary, sharedMapTileUrl } from '@/api/sharedMap'
import { fmtNumber } from '@/lib/format'
import { type MapFilterState, validMapDates } from '@/lib/mapFilterState'
import { HEATMAP_SOURCE_ID, heatmapFilterParams } from '@/lib/mapHeatmap'
import { watchTileSource } from '@/lib/watchTileSource'
import type { MapRef } from './mapRef'
import { NOTICE_MS } from './useMapNotice'

interface Options {
  mapRef: MapRef
  styleVersion: number
  userId: string
  active: boolean
  filters: MapFilterState
  /** What the own heatmap is drawn with. */
  own: { teleportThresholdM: number; revision: number; waiting: boolean }
}

/**
 * The own heatmap as others may see it: only shared trips, without the parts in
 * private zones. Gives the address of its tiles and what to say about them.
 */
export function useSharedHeatmap({ mapRef, styleVersion, userId, active, filters, own }: Options) {
  const params = heatmapFilterParams(filters, own.teleportThresholdM)
  // The server refuses a period that ends before it starts. No trip lies in it.
  const validPeriod = validMapDates(filters)
  const ready = !!styleVersion && !!userId && !own.waiting
  const tileUrl = active && ready && validPeriod ? sharedMapTileUrl(params) : null

  // Zones and what is shared may have changed since the last look, so nothing is kept while it is not shown.
  const summary = useQuery({
    queryKey: ['shared-map-summary', userId, params.toString(), own.revision, !!tileUrl],
    queryFn: ({ signal }) => fetchSharedMapSummary(params, signal),
    enabled: !!tileUrl,
    staleTime: 0,
    gcTime: 0,
    // The count belongs to the tiles on the map, which are not read again then.
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })

  const [incomplete, setIncomplete] = useState(false)
  useEffect(() => {
    const map = mapRef.current
    if (!map || !tileUrl) return
    const stop = watchTileSource(map, HEATMAP_SOURCE_ID, state => {
      if (state.incomplete !== undefined) setIncomplete(state.incomplete)
    })
    return () => {
      stop()
      setIncomplete(false)
    }
  }, [mapRef, styleVersion, tileUrl])

  const notice = useSharedNotice(
    active && !validPeriod ? { data: { total: 0, shared: 0 }, isError: false } : summary,
    incomplete,
    heatmapFilterParams(filters).size > 0,
  )
  return { tileUrl, notice: active ? notice : null }
}

function useSharedNotice(
  { data, isError }: { data?: { total: number; shared: number }; isError: boolean },
  failed: boolean,
  filtered: boolean,
): string | null {
  const { t } = useTranslation()
  const [over, setOver] = useState(false)
  // Only the good case goes away: an empty map must not look like an error, nor an error like an empty map.
  const passing = !failed && !isError && !!data?.shared
  useEffect(() => {
    setOver(false)
    if (!passing) return
    const timer = setTimeout(() => setOver(true), NOTICE_MS)
    return () => clearTimeout(timer)
  }, [passing])

  if (isError) return t('map.sharedView.failed')
  if (failed) return t('map.sharedView.incomplete')
  if (!data) return t('map.sharedView.title')
  if (!data.total) return t(filtered ? 'map.sharedView.filteredOut' : 'map.sharedView.noTrips')
  if (passing && over) return null
  return t('map.sharedView.count', {
    count: data.total,
    shared: fmtNumber(data.shared, 0),
    total: fmtNumber(data.total, 0),
  })
}
