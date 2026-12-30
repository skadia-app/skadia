import { useEffect, useRef } from 'react'
import * as maplibregl from '@/lib/maplibre'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { applyMapStyle } from '@/lib/applyMapStyle'
import { escapeHtml } from '@/lib/html'
import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'

export interface TrackLocationPin {
  lat: number
  lng: number
  name: string
  color: string
}

export function useTrackLocationPinMap(
  locationPin: TrackLocationPin | undefined,
  resolvedStyle: UseBaseMapStyleResult['style'],
  resolvedStyleKey: UseBaseMapStyleResult['styleKey'],
) {
  const locationPinMapContainerRef = useRef<HTMLDivElement>(null)
  const locationPinMapRef = useRef<maplibregl.Map | null>(null)
  const appliedPinStyleKeyRef = useRef<string | null>(null)
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null

  // Location-pin map for indoor activities without GPS.
  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!locationPinMapContainerRef.current || !locationPin || !initStyle) return
    appliedPinStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container: locationPinMapContainerRef.current,
      style: initStyle,
      center: [locationPin.lng, locationPin.lat],
      zoom: 15,
      attributionControl: {},
      transformRequest: mapRequestTransform,
    })

    const el = document.createElement('div')
    el.style.cssText =
      'width:18px;height:18px;border-radius:50%;border:3px solid white;box-shadow:0 2px 8px rgba(0,0,0,0.4);'
    el.style.backgroundColor = safeCssColor(locationPin.color, DEFAULT_TAG_COLOR)
    new maplibregl.Marker({ element: el })
      .setLngLat([locationPin.lng, locationPin.lat])
      .setPopup(new maplibregl.Popup({ offset: 25 }).setHTML(`<strong>${escapeHtml(locationPin.name)}</strong>`))
      .addTo(map)

    locationPinMapRef.current = map
    return () => {
      map.remove()
      locationPinMapRef.current = null
    }
  }, [locationPin?.lat, locationPin?.lng, locationPin?.name, locationPin?.color, hasStyle]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    applyMapStyle(locationPinMapRef.current, resolvedStyle, resolvedStyleKey, appliedPinStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])
  return locationPinMapContainerRef
}
