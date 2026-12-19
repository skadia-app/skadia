import { useState } from 'react'
import type { Tag } from '@/api/tags'
import type { ZoneData } from '@/components/ZoneEditor'
import { centroid } from '@/lib/geoUtils'

// Location type for tag: pin=simple pin, circle=zone with radius, polygon=zone with polygon
type LocationType = 'pin' | 'circle' | 'polygon'

function deriveInitialLocationType(tag?: Tag): LocationType {
  if (tag?.zone?.zone_type === 'circle') return 'circle'
  if (tag?.zone?.zone_type === 'polygon') return 'polygon'
  return 'pin'
}

export function useTagLocation(tag?: Tag) {
  const isSystemTag = Boolean(tag?.is_system)
  // Location state (custom tags only)
  const [isLocationTag, setIsLocationTag] = useState(() => !isSystemTag && (tag?.lat != null || tag?.zone != null))
  const [locationLat, setLocationLat] = useState<string>(() => (!isSystemTag ? (tag?.lat?.toString() ?? '') : ''))
  const [locationLng, setLocationLng] = useState<string>(() => (!isSystemTag ? (tag?.lng?.toString() ?? '') : ''))
  // Location type: pin (simple pin), circle (zone with radius), polygon (zone with polygon)
  const [locationType, setLocationType] = useState<LocationType>(() => deriveInitialLocationType(tag))
  // Current zone value as entered in ZoneEditor
  const [zoneData, setZoneData] = useState<ZoneData>(() => {
    if (tag?.zone?.zone_type === 'circle' && tag.zone.center && tag.zone.radius_m != null) {
      return { mode: 'circle', center: tag.zone.center, radiusM: tag.zone.radius_m }
    }
    if (tag?.zone?.zone_type === 'polygon' && tag.zone.polygon) {
      const poly = typeof tag.zone.polygon === 'string' ? JSON.parse(tag.zone.polygon) : tag.zone.polygon
      const points = poly.coordinates[0]?.slice(0, -1) as [number, number][] | undefined
      const center: [number, number] | undefined =
        tag.lng != null && tag.lat != null ? [tag.lng, tag.lat] : points?.length ? centroid(points) : undefined
      return { mode: 'polygon', polygon: poly, center }
    }
    const lat = tag?.lat != null ? parseFloat(String(tag.lat)) : 51.16
    const lng = tag?.lng != null ? parseFloat(String(tag.lng)) : 10.45
    return { mode: locationType === 'polygon' ? 'polygon' : 'circle', center: [lng, lat], radiusM: 500 }
  })

  function onZoneChange(z: ZoneData) {
    // Keep the inactive geometry draft when the editor switches modes.
    setZoneData(previous => ({
      ...previous,
      ...z,
      ...(z.mode === 'polygon' ? { polygon: z.polygon } : {}),
    }))
    // Derive base coordinates from the zone center
    if (z.center) {
      setLocationLat(z.center[1].toFixed(6))
      setLocationLng(z.center[0].toFixed(6))
    } else if (z.polygon?.coordinates?.[0]?.length) {
      // Polygon: calculate centroid from outer ring
      const ring = z.polygon.coordinates[0]
      const n = ring.length
      let sumLng = 0,
        sumLat = 0
      for (const pt of ring) {
        sumLng += pt[0]
        sumLat += pt[1]
      }
      setLocationLng((sumLng / n).toFixed(6))
      setLocationLat((sumLat / n).toFixed(6))
    }
  }

  function onCoordinatesChange(lat: number, lng: number) {
    setLocationLat(lat.toFixed(6))
    setLocationLng(lng.toFixed(6))
  }

  return {
    isLocationTag,
    setIsLocationTag,
    locationLat,
    setLocationLat,
    locationLng,
    setLocationLng,
    locationType,
    setLocationType,
    zoneData,
    onZoneChange,
    onCoordinatesChange,
  }
}

export type TagLocationState = ReturnType<typeof useTagLocation>
