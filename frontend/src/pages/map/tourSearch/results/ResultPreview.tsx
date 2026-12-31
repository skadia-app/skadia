import { useEffectEvent, useLayoutEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { fetchMapSearchDetail, type MapSearch, type MapSearchItem } from '@/api/mapSearch'
import { TrackPreviewCard, PreviewBack } from '@/components/map/TrackPreviewCard'
import { trackMeasurements } from '@/components/map/TrackPreviewRow'
import { useAccentColor } from '@/lib/accentColor'
import type { MapArea } from '@/lib/mapLayerArea'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import type { SportRef } from '@/lib/sportColors'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { Incomplete, MatchSport, PassageMeasurements, ResultProgress } from './ResultSummary'
import { searchFailure, type SearchFailure } from './useSearchPages'
import { highlightTrack, resultTrack } from './resultTrack'

interface Props {
  item: MapSearchItem
  search: MapSearch
  map: MapLibreMap | null
  styleVersion: number
  getSportColor?: (sport: SportRef) => string
  onChanged: () => void
  onVerified: () => void
  onClose: () => void
  onOpen: () => void
  onZoom: (bounds: MapArea) => void
  showCard: boolean
}

// Keyed by the identity of the checked row. Neither the page's track ids nor an
// inspector bounding box are proof that a recording may still be drawn.
export function ResultPreview({
  item: initialItem,
  search,
  map,
  styleVersion,
  getSportColor,
  onChanged,
  onVerified,
  onClose,
  onOpen,
  onZoom,
  showCard,
}: Props) {
  const { t } = useTranslation()
  // A separately restored pin may later appear on an adjacent page as a
  // second object with the same identity. Keep its checked detail mounted.
  const [item] = useState(initialItem)
  const passage = 'duration_s' in item
  const { accent } = useAccentColor()
  const units = useUnitFormatters()
  const [track, setTrack] = useState<ReturnType<typeof resultTrack> | null>(null)
  const [failure, setFailure] = useState<SearchFailure>()
  const [attempt, setAttempt] = useState(0)
  const changed = useEffectEvent(onChanged)
  const verified = useEffectEvent(onVerified)
  useLayoutEffect(() => {
    const request = new AbortController()
    fetchMapSearchDetail(search, item, request.signal)
      .then(data => {
        if (request.signal.aborted) return
        if (data.id !== item.id) throw new Error('Unexpected map search result')
        setTrack(resultTrack(data))
        verified()
      })
      .catch(error => {
        if (request.signal.aborted) return
        if (
          error instanceof ApiError &&
          (error.status === 404 || (passage && error.status === 409 && error.json?.code === 'map_search_changed'))
        )
          changed()
        else setFailure(searchFailure(error))
      })
    return () => request.abort()
  }, [search, item, passage, attempt])
  useLayoutEffect(() => {
    if (map && styleVersion && track) return highlightTrack(map, track.geometry, accent.shade500)
  }, [map, styleVersion, track, accent.shade500])

  if (!showCard) return null
  if (!track)
    return (
      <>
        <PreviewBack onClick={onClose} />
        <ResultProgress
          passages={passage}
          reason={failure}
          retry={
            failure
              ? () => {
                  setFailure(undefined)
                  setAttempt(n => n + 1)
                }
              : undefined
          }
        />
      </>
    )
  return (
    <>
      {track.incomplete && <Incomplete passages={passage} />}
      <TrackPreviewCard
        item={{ ...item, bbox: map && styleVersion ? track.bounds : null }}
        measurements={passage ? <PassageMeasurements item={item} /> : trackMeasurements(item, units)}
        zoomLabel={passage ? t('map.tourSearch.passages.zoom') : undefined}
        metadata={passage ? <MatchSport item={item} withDate /> : undefined}
        subtitle={passage ? undefined : <MatchSport item={item} />}
        getSportColor={getSportColor}
        onBackToList={onClose}
        onOpenActivity={onOpen}
        onZoomToTrack={onZoom}
      />
    </>
  )
}
