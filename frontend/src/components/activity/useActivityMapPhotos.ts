import { useEffect, useMemo, type RefObject } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { listActivityPhotos, type ActivityPhoto } from '@/api/activityPhotos'
import { apiDownload } from '@/api/client'

type PositionedPhoto = ActivityPhoto & { lat: number; lng: number }
type PhotoView = 'detail' | 'fullscreen'

export function usePositionedActivityPhotos(activityId: string | undefined) {
  const { data: allPhotos = [] } = useQuery({
    queryKey: ['activity-photos', activityId],
    queryFn: () => listActivityPhotos(activityId!),
    enabled: !!activityId,
    staleTime: 1000 * 60 * 5,
  })
  return useMemo(() => allPhotos.filter((p): p is PositionedPhoto => p.lat != null && p.lng != null), [allPhotos])
}

function photoElement(view: PhotoView) {
  // MapLibre owns the absolute positioning of the outer element.
  const element = document.createElement('div')
  element.style.cssText =
    view === 'detail' ? 'cursor:pointer;filter:drop-shadow(0 1px 4px rgba(0,0,0,0.5));' : 'cursor:pointer;'
  const box = document.createElement('div')
  box.style.cssText = 'width:40px;height:30px;border-radius:3px;border:2px solid white;overflow:hidden;background:#444;'
  if (view === 'fullscreen') box.style.boxShadow = '0 1px 4px rgba(0,0,0,0.4)'
  const triangle = document.createElement('div')
  triangle.style.cssText =
    'width:0;height:0;border-left:5px solid transparent;border-right:5px solid transparent;border-top:6px solid white;margin:0 auto;'
  element.appendChild(box)
  element.appendChild(triangle)
  return { element, box }
}

interface PhotoMarkerOptions {
  mapRef: RefObject<maplibregl.Map | null>
  photoCleanupRef: RefObject<(() => void) | null>
  positionedPhotos: PositionedPhoto[]
  enabled: boolean
  view: PhotoView
  /** The detail map exposes its instance in state so stale effects cannot mount on a removed map. */
  expectedMap?: maplibregl.Map | null
}

/** Each overlay generation owns its markers and thumbnail URLs, including late download responses. */
export function useActivityPhotoMarkers({
  mapRef,
  photoCleanupRef,
  positionedPhotos,
  enabled,
  view,
  expectedMap,
}: PhotoMarkerOptions) {
  useEffect(() => {
    const map = mapRef.current
    if (!map || !enabled || (expectedMap !== undefined && expectedMap !== map)) return

    let active = true
    const markers: maplibregl.Marker[] = []
    const blobUrls: string[] = []
    const disposePhotos = () => {
      if (!active) return
      active = false
      markers.forEach(marker => marker.remove())
      blobUrls.forEach(url => URL.revokeObjectURL(url))
      if (photoCleanupRef.current === disposePhotos) photoCleanupRef.current = null
    }
    // Both map lifecycles dispose the generation before removing the map.
    photoCleanupRef.current = disposePhotos

    for (const photo of positionedPhotos) {
      const { element, box } = photoElement(view)
      markers.push(new maplibregl.Marker({ element, anchor: 'bottom' }).setLngLat([photo.lng, photo.lat]).addTo(map))
      if (view === 'fullscreen' && !photo.thumb_url) continue
      apiDownload(photo.thumb_url)
        .then(({ blob }) => {
          if (!active) return
          const blobUrl = URL.createObjectURL(blob)
          blobUrls.push(blobUrl)
          const image = document.createElement('img')
          image.src = blobUrl
          image.style.cssText = 'width:100%;height:100%;object-fit:cover;'
          if (view === 'fullscreen') image.style.display = 'block'
          box.replaceChildren(image)
        })
        .catch(() => {})
    }
    return disposePhotos
  }, [mapRef, photoCleanupRef, positionedPhotos, enabled, view, expectedMap])
}
