import { useEffectEvent, useLayoutEffect, useState } from 'react'
import { ApiError } from '@/api/client'
import { fetchMapSearchDetail, type MapSearch, type MapSearchItem } from '@/api/mapSearch'
import { TrackPreviewCard, PreviewBack } from '@/components/map/TrackPreviewCard'
import { trackMeasurements } from '@/components/map/TrackPreviewRow'
import { useAccentColor } from '@/lib/accentColor'
import type { MapArea } from '@/lib/mapLayerArea'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import type { SportRef } from '@/lib/sportColors'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { Incomplete, MatchSport, ResultProgress } from './ResultSummary'
import { highlightTrack, resultTrack } from './resultTrack'

interface Props {
  item: MapSearchItem
  search: MapSearch
  map: MapLibreMap | null
  styleVersion: number
  getSportColor?: (sport: SportRef) => string
  onMissing: () => void
  onClose: () => void
  onOpen: () => void
  onZoom: (bounds: MapArea) => void
  showCard: boolean
}

// Mounted with the outing id as key. Neither the page's track ids nor an
// inspector bounding box are proof that a recording may still be drawn.
export function ResultPreview({
  item,
  search,
  map,
  styleVersion,
  getSportColor,
  onMissing,
  onClose,
  onOpen,
  onZoom,
  showCard,
}: Props) {
  const { accent } = useAccentColor()
  const units = useUnitFormatters()
  const [track, setTrack] = useState<ReturnType<typeof resultTrack> | null>(null)
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const missing = useEffectEvent(onMissing)
  useLayoutEffect(() => {
    const request = new AbortController()
    fetchMapSearchDetail(search, item.id, request.signal)
      .then(data => {
        if (request.signal.aborted) return
        if (data.id !== item.id) throw new Error('Unexpected map search outing')
        setTrack(resultTrack(data))
      })
      .catch(error => {
        if (request.signal.aborted) return
        if (error instanceof ApiError && error.status === 404) missing()
        else setFailed(true)
      })
    return () => request.abort()
  }, [search, item.id, attempt])
  useLayoutEffect(() => {
    if (map && styleVersion && track) return highlightTrack(map, track.geometry, accent.shade500)
  }, [map, styleVersion, track, accent.shade500])

  if (!showCard) return null
  if (!track)
    return (
      <>
        <PreviewBack onClick={onClose} />
        <ResultProgress
          retry={
            failed
              ? () => {
                  setFailed(false)
                  setAttempt(n => n + 1)
                }
              : undefined
          }
        />
      </>
    )
  return (
    <>
      {track.incomplete && <Incomplete />}
      <TrackPreviewCard
        item={{ ...item, bbox: map && styleVersion ? track.bounds : null }}
        measurements={trackMeasurements(item, units)}
        subtitle={<MatchSport item={item} />}
        getSportColor={getSportColor}
        onBackToList={onClose}
        onOpenActivity={onOpen}
        onZoomToTrack={onZoom}
      />
    </>
  )
}
