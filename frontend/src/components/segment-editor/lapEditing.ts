import { useCallback, useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'
import { previewLapCourse, type LapPreviewReason, type PreviewLap } from '@/api/segments'
import type * as maplibregl from '@/lib/maplibre'
import { attachClicks } from '@/lib/mapClicks'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import { EDIT_COLOR, EDIT_COLOR_ALTERNATE } from './editorColors'
import { editLineLayers, editPointLayers } from './editorLayers'
import { buildNewSegmentSportPatch } from './segmentSave'
import { clickedTrackPoint } from './trackClicks'
import type { TrackPoint } from './TrackModeBottomBar'
import { ACTIVITY_TRACK_ARROWS_LAYER, LAP_FINISH_LAYER, type useSegmentEditorMap } from './useSegmentEditorMap'

type LapMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

type Position = Pick<TrackPoint, 'lat' | 'lng'>

const LAPS = 'editor:laps'

const NO_LAPS: PreviewLap[] = []

/** Neighbouring laps have different colors, on the map and in the list. */
export const lapColor = (index: number) => (index % 2 === 0 ? EDIT_COLOR : EDIT_COLOR_ALTERNATE)

/** The chosen finish, and the lap course that the server makes from it. */
export interface LapCourse {
  /** The chosen point, and with laps the start of the line, which can be a few meters beside it. */
  finish: Position | null
  chooseFinish: (point: Position) => void
  clearFinish: () => void
  /** The laps that the activity gets times for. */
  laps: PreviewLap[]
  /** The line to save, only if there are laps. */
  track: string | null
  /** The length of this line. */
  lengthM: number | null
  /** Why there are no laps. */
  reason: LapPreviewReason | null
  loading: boolean
  failed: boolean
  retry: () => void
}

export function useLapCourse(
  mode: SegmentEditorModalProps['mode'],
  activityId: string | undefined,
  sportTypes: readonly string[] | null,
): LapCourse {
  const [chosen, setChosen] = useState<Position | null>(null)
  const clearFinish = useCallback(() => setChosen(null), [])
  const sports = useMemo(() => buildNewSegmentSportPatch('lap', sportTypes), [sportTypes])

  const { data, isFetching, isError, refetch } = useQuery({
    queryKey: ['segment-lap-preview', activityId, chosen?.lat, chosen?.lng, sports],
    queryFn: ({ signal }) =>
      previewLapCourse({ activity_id: activityId!, lat: chosen!.lat, lng: chosen!.lng, ...sports }, signal),
    enabled: mode === 'lap' && chosen !== null && activityId !== undefined,
    // Without a connection it fails with a message instead of waiting silently.
    networkMode: 'always',
    retry: false,
    // The activity can change between two uses of the editor, but not while it is open.
    staleTime: Infinity,
    gcTime: 0,
  })
  const laps = data?.laps ?? NO_LAPS
  const track = laps.length > 0 ? (data?.track_geojson ?? null) : null
  const finish = useMemo(() => {
    if (track === null) return chosen
    const [lng, lat] = (JSON.parse(track) as GeoJSON.LineString).coordinates[0]
    return { lat, lng }
  }, [track, chosen])

  return {
    finish,
    chooseFinish: setChosen,
    clearFinish,
    laps,
    track,
    lengthM: track === null ? null : (data?.length_m ?? null),
    reason: data?.reason ?? null,
    loading: isFetching,
    failed: isError && !isFetching,
    retry: refetch,
  }
}

export function useLapCourseMap(
  mode: SegmentEditorModalProps['mode'],
  { mapRef, hasStyle, styleVersion }: LapMap,
  trackPoints: TrackPoint[],
  { finish, chooseFinish, laps }: LapCourse,
  t: TFunction,
) {
  useEffect(() => {
    const map = mapRef.current
    if (!map || !hasStyle || mode !== 'lap') return
    return attachClicks(map, e => {
      const index = clickedTrackPoint(map, trackPoints, e)
      if (index !== null) chooseFinish(trackPoints[index])
    }).detach
  }, [mapRef, hasStyle, mode, trackPoints, chooseFinish])

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || mode !== 'lap') return
    const lines: GeoJSON.FeatureCollection = {
      type: 'FeatureCollection',
      features: laps.map((lap, index) => ({
        type: 'Feature',
        properties: { color: lapColor(index) },
        geometry: { type: 'LineString', coordinates: lap.coordinates },
      })),
    }
    // Below the arrows of the track, which also show the direction of the laps.
    const arrows = map.getLayer(ACTIVITY_TRACK_ARROWS_LAYER) ? ACTIVITY_TRACK_ARROWS_LAYER : undefined
    showOnMap(map, LAPS, lines, editLineLayers(LAPS, LAPS, ['get', 'color']), arrows)
    showOnMap(
      map,
      LAP_FINISH_LAYER,
      {
        type: 'FeatureCollection',
        features: finish
          ? [
              {
                type: 'Feature',
                properties: { label: t('segmentEditor.checkpoint.finishShort') },
                geometry: { type: 'Point', coordinates: [finish.lng, finish.lat] },
              },
            ]
          : [],
      },
      editPointLayers(LAP_FINISH_LAYER, `${LAP_FINISH_LAYER}-label`, LAP_FINISH_LAYER),
    )
  }, [mapRef, mode, laps, finish, styleVersion, t])
}

function showOnMap(
  map: maplibregl.Map,
  sourceId: string,
  data: GeoJSON.FeatureCollection,
  layers: maplibregl.AddLayerObject[],
  before?: string,
) {
  const source = map.getSource(sourceId) as maplibregl.GeoJSONSource | undefined
  if (source) {
    source.setData(data)
    return
  }
  map.addSource(sourceId, { type: 'geojson', data })
  for (const layer of layers) map.addLayer(layer, before)
}
