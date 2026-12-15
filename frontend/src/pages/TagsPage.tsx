import { Fragment, useRef, useEffect, useState } from 'react'
import { useQuery, useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { Link, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import {
  fetchTags,
  createTag,
  updateTag,
  deleteTag,
  getTagDeleteImpact,
  getTagMergePreview,
  mergeTags,
  fetchTagActivities,
  unassignActivitiesFromTag,
  upsertTagZone,
  deleteTagZone,
  deleteOrphanTag,
  seedDefaultTags,
} from '@/api/tags'
import { getTagTextColor, getTagBadgeStyle } from '@/lib/tagUtils'
import type { Tag, TagActivity, TagMergeConflictResult } from '@/api/tags'
import { ModalShell } from '@/components/ui/ModalShell'
import ZoneEditor from '@/components/ZoneEditor'
import type { ZoneData } from '@/components/ZoneEditor'
import { fmtDateCompact } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { displayTagName } from '@/lib/i18nDisplay'
import { sportLabel } from '@/lib/sportTaxonomy'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import * as maplibregl from '@/lib/maplibre'
import 'maplibre-gl/dist/maplibre-gl.css'
import ColorPicker from '@/components/ColorPicker'
import { useModal } from '@/lib/modal'
import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'

// ---------------------------------------------------------------------------
// Colour palette
// ---------------------------------------------------------------------------

const colorPalette = [
  { color: '#f97316', text: '#ffffff', labelKey: 'orange' },
  { color: '#3b82f6', text: '#ffffff', labelKey: 'blue' },
  { color: '#10b981', text: '#ffffff', labelKey: 'green' },
  { color: '#8b5cf6', text: '#ffffff', labelKey: 'purple' },
  { color: '#f43f5e', text: '#ffffff', labelKey: 'pink' },
  { color: '#06b6d4', text: '#ffffff', labelKey: 'cyan' },
  { color: '#eab308', text: '#1a1a1a', labelKey: 'yellow' },
  { color: '#6b7280', text: '#ffffff', labelKey: 'gray' },
]

const knownTagCategoryKeys = new Set(['custom', 'system', 'weather', 'standort', 'orphan'])

function tagCategoryKey(category?: string | null): string {
  if (!category) return 'custom'
  return knownTagCategoryKeys.has(category) ? category : 'unknown'
}

// ---------------------------------------------------------------------------
// Location pin mini-map
// ---------------------------------------------------------------------------

function LocationPinMiniMap({
  lat,
  lng,
  onCoordinatesChange,
}: {
  lat: number | null
  lng: number | null
  onCoordinatesChange: (lat: number, lng: number) => void
}) {
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const container = mapContainerRef.current
    const initStyle = resolvedStyleRef.current
    if (!container || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container,
      style: initStyle,
      center: [lng ?? 10.0, lat ?? 51.0],
      zoom: lat != null ? 11 : 5,
      attributionControl: { compact: true },
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map

    map.on('load', () => {
      const marker = new maplibregl.Marker({ color: '#f97316', draggable: true })
        .setLngLat([lng ?? 10.0, lat ?? 51.0])
        .addTo(map)
      markerRef.current = marker

      marker.on('dragend', () => {
        const { lat: newLat, lng: newLng } = marker.getLngLat()
        onCoordinatesChange(newLat, newLng)
      })

      map.on('click', e => {
        const { lat: newLat, lng: newLng } = e.lngLat
        marker.setLngLat([newLng, newLat])
        onCoordinatesChange(newLat, newLng)
      })
    })

    return () => {
      map.remove()
      mapRef.current = null
      markerRef.current = null
    }
  }, [hasStyle]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  // Sync marker when lat/lng changes externally (e.g., user types in inputs)
  useEffect(() => {
    const map = mapRef.current
    const marker = markerRef.current
    if (!map || !marker || lat == null || lng == null) return
    marker.setLngLat([lng, lat])
    if (!map.getBounds().contains([lng, lat])) {
      map.flyTo({ center: [lng, lat], zoom: 11 })
    }
  }, [lat, lng])

  return (
    <div
      ref={mapContainerRef}
      className="w-full rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700"
      style={{ height: 400 }}
    />
  )
}

function invalidateTagLifecycleQueries(queryClient: QueryClient) {
  queryClient.invalidateQueries({ queryKey: ['tags'] })
  queryClient.invalidateQueries({ queryKey: ['tag-activities'] })
  queryClient.invalidateQueries({ queryKey: ['tag-delete-impact'] })
  queryClient.invalidateQueries({ queryKey: ['tag-merge-preview'] })
  queryClient.invalidateQueries({ queryKey: ['activities'] })
  queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
  queryClient.invalidateQueries({ queryKey: ['activity'] })
  queryClient.invalidateQueries({ queryKey: ['routes'] })
  queryClient.invalidateQueries({ queryKey: ['route'] })
  queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
  queryClient.invalidateQueries({ queryKey: ['rule-preview'] })
}

// ---------------------------------------------------------------------------
// Main TagForm component
// ---------------------------------------------------------------------------

// Location type for tag: pin=simple pin, circle=zone with radius, polygon=zone with polygon
type LocationType = 'pin' | 'circle' | 'polygon'

function deriveInitialLocationType(tag?: Tag): LocationType {
  if (tag?.zone?.zone_type === 'circle') return 'circle'
  if (tag?.zone?.zone_type === 'polygon') return 'polygon'
  if (tag?.lat != null) return 'pin'
  return 'pin'
}

function TagForm({ tag, onSave, onCancel }: { tag?: Tag; onSave: () => void; onCancel: () => void }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const isSystemTag = Boolean(tag?.is_system)
  const displayedSystemName = tag && isSystemTag ? displayTagName(tag, t) : null
  const [name, setName] = useState(tag?.name ?? '')
  // The picker only produces hex colors; a stored value that is not one starts as the default.
  const [color, setColor] = useState(() => (tag ? safeCssColor(tag.color, DEFAULT_TAG_COLOR) : colorPalette[0].color))
  const [description, setDescription] = useState(tag?.description ?? '')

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
      return { mode: 'polygon', polygon: poly }
    }
    const lat = tag?.lat ? parseFloat(String(tag.lat)) : 51.16
    const lng = tag?.lng ? parseFloat(String(tag.lng)) : 10.45
    return { mode: locationType === 'polygon' ? 'polygon' : 'circle', center: [lng, lat], radiusM: 500 }
  })

  const createMut = useMutation({
    mutationFn: async () => {
      const lat = isLocationTag && locationLat ? parseFloat(locationLat) : undefined
      const lng = isLocationTag && locationLng ? parseFloat(locationLng) : undefined
      const newTag = await createTag({
        name: name.trim(),
        color,
        text_color: getTagTextColor(color),
        description: description.trim() || undefined,
        lat: isLocationTag ? (lat ?? null) : undefined,
        lng: isLocationTag ? (lng ?? null) : undefined,
      })
      // Save zone if applicable
      if (isLocationTag && locationType !== 'pin' && zoneData) {
        await upsertTagZone(newTag.id, {
          zone_type: zoneData.mode,
          center: zoneData.mode === 'circle' ? zoneData.center : undefined,
          radius_m: zoneData.mode === 'circle' ? zoneData.radiusM : undefined,
          polygon: zoneData.mode === 'polygon' && zoneData.polygon ? JSON.stringify(zoneData.polygon) : undefined,
        })
      }
      return newTag
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      onSave()
    },
  })

  const updateMut = useMutation({
    mutationFn: async () => {
      const payload: Parameters<typeof updateTag>[1] = {
        color,
        text_color: getTagTextColor(color),
        description: description.trim(),
      }
      if (!isSystemTag) {
        const lat = isLocationTag && locationLat ? parseFloat(locationLat) : null
        const lng = isLocationTag && locationLng ? parseFloat(locationLng) : null
        payload.name = name.trim()
        payload.lat = isLocationTag ? lat : null
        payload.lng = isLocationTag ? lng : null
      }
      const updatedTag = await updateTag(tag!.id, payload)
      // Upsert or delete zone based on type selection (custom tags only)
      if (!isSystemTag) {
        if (isLocationTag && locationType !== 'pin' && zoneData) {
          await upsertTagZone(tag!.id, {
            zone_type: zoneData.mode,
            center: zoneData.mode === 'circle' ? zoneData.center : undefined,
            radius_m: zoneData.mode === 'circle' ? zoneData.radiusM : undefined,
            polygon: zoneData.mode === 'polygon' && zoneData.polygon ? JSON.stringify(zoneData.polygon) : undefined,
          })
        } else if (tag?.zone && (locationType === 'pin' || !isLocationTag)) {
          // User switched to pin or removed location — delete any existing zone
          try {
            await deleteTagZone(tag!.id)
          } catch {
            /* ignore if no zone */
          }
        }
      }
      return updatedTag
    },
    onSuccess: () => {
      invalidateTagLifecycleQueries(queryClient)
      onSave()
    },
  })

  const isPending = createMut.isPending || updateMut.isPending
  const errorMsg =
    (createMut.error ?? updateMut.error) instanceof Error ? (createMut.error ?? updateMut.error)?.message : null

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!isSystemTag && !name.trim()) return
    tag ? updateMut.mutate() : createMut.mutate()
  }

  function selectColor(c: (typeof colorPalette)[number]) {
    setColor(c.color)
  }

  function selectCustomColor(hex: string) {
    setColor(hex)
  }

  return (
    <form onSubmit={handleSubmit} className="space-y-5">
      {/* Name */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('tagsPage.form.name')}
        </label>
        <input
          value={displayedSystemName ?? name}
          onChange={e => setName(e.target.value)}
          disabled={isSystemTag}
          title={isSystemTag ? t('tagsPage.form.systemNameLockedHint') : undefined}
          placeholder={t('tagsPage.form.namePlaceholder')}
          className="w-full px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400 disabled:opacity-60 disabled:cursor-not-allowed disabled:bg-neutral-100 dark:disabled:bg-neutral-800/50"
          required={!isSystemTag}
        />
        {isSystemTag && (
          <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
            {t('tagsPage.form.systemNameLockedHint')}
          </p>
        )}
      </div>

      {/* Description */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('tagsPage.form.description')}
        </label>
        <input
          value={description}
          onChange={e => setDescription(e.target.value)}
          placeholder={t('tagsPage.form.descriptionPlaceholder')}
          className="w-full px-3 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
        />
      </div>

      {/* Color */}
      <div>
        <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1.5">
          {t('tagsPage.form.color')}
        </label>
        <div className="flex items-center gap-2 flex-wrap">
          {colorPalette.map(c => (
            <button
              key={c.color}
              type="button"
              onClick={() => selectColor(c)}
              className={`w-6 h-6 rounded-full border-2 transition-all cursor-pointer ${
                color === c.color ? 'border-accent-DEFAULT scale-120' : 'border-transparent scale-100'
              }`}
              style={{ backgroundColor: c.color }}
              title={t(`tagsPage.colors.${c.labelKey}`)}
            />
          ))}
          <ColorPicker value={color} onChange={selectCustomColor} />
          <span className="ml-1 px-2.5 py-1 rounded-full text-xs font-medium" style={getTagBadgeStyle(color)}>
            {displayedSystemName || name || t('tagsPage.form.preview')}
          </span>
        </div>
      </div>

      {/* Location section (hidden for system tags — category & coordinates are protected) */}
      {!isSystemTag && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
          <button
            type="button"
            onClick={() => setIsLocationTag(!isLocationTag)}
            className="w-full flex items-center justify-between px-4 py-3 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors cursor-pointer"
          >
            <span className="flex items-center gap-2">
              <svg className="w-4 h-4 text-neutral-400" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M9.69 18.933l.003.001C9.89 19.02 10 19 10 19s.11.02.308-.066l.002-.001.006-.003.018-.008a5.741 5.741 0 00.281-.14c.186-.096.446-.24.757-.433.62-.384 1.445-.966 2.274-1.765C15.302 15.957 17 13.514 17 10c0-3.866-3.582-7-8-7S2 6.134 2 10c0 3.514 1.698 5.957 3.355 7.584a13.731 13.731 0 002.273 1.765 11.842 11.842 0 00.757.433 5.766 5.766 0 00.282.14l.018.008.006.003zM10 11.25a1.25 1.25 0 100-2.5 1.25 1.25 0 000 2.5z"
                  clipRule="evenodd"
                />
              </svg>
              <span>{t('tagsPage.form.location')}</span>
              {isLocationTag && locationLat && locationLng && (
                <span className="text-xs font-normal text-accent-DEFAULT">
                  {parseFloat(locationLat).toFixed(4)}, {parseFloat(locationLng).toFixed(4)}
                </span>
              )}
            </span>
            <div className="flex items-center gap-2">
              <span
                className={`w-9 h-5 rounded-full transition-colors flex items-center ${isLocationTag ? 'bg-accent-DEFAULT' : 'bg-neutral-200 dark:bg-neutral-700'}`}
              >
                <span
                  className={`w-4 h-4 rounded-full bg-white shadow mx-0.5 transition-transform ${isLocationTag ? 'translate-x-4' : ''}`}
                />
              </span>
            </div>
          </button>

          {isLocationTag && (
            <div className="px-4 py-3 border-t border-neutral-200 dark:border-neutral-800 space-y-4">
              {/* Koordinaten-Eingabe + Karte — nur bei Pin-Modus */}
              {locationType === 'pin' && (
                <>
                  <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('tagsPage.form.pinHint')}</p>
                  <LocationPinMiniMap
                    lat={locationLat ? parseFloat(locationLat) : null}
                    lng={locationLng ? parseFloat(locationLng) : null}
                    onCoordinatesChange={(lat, lng) => {
                      setLocationLat(lat.toFixed(6))
                      setLocationLng(lng.toFixed(6))
                    }}
                  />
                  <div className="flex items-center gap-3">
                    <div className="flex-1">
                      <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                        {t('tagsPage.form.latitude')}
                      </label>
                      <input
                        type="number"
                        step="any"
                        min="-90"
                        max="90"
                        value={locationLat}
                        onChange={e => setLocationLat(e.target.value)}
                        placeholder={t('tagsPage.form.latitudePlaceholder')}
                        className="w-full px-2 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
                      />
                    </div>
                    <div className="flex-1">
                      <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                        {t('tagsPage.form.longitude')}
                      </label>
                      <input
                        type="number"
                        step="any"
                        min="-180"
                        max="180"
                        value={locationLng}
                        onChange={e => setLocationLng(e.target.value)}
                        placeholder={t('tagsPage.form.longitudePlaceholder')}
                        className="w-full px-2 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
                      />
                    </div>
                  </div>
                </>
              )}

              {/* Location type: pin / radius / polygon */}
              <div>
                <label className="block text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-2">
                  {t('tagsPage.form.locationType')}
                </label>
                <div className="flex items-center gap-2">
                  {/* Pin */}
                  <button
                    type="button"
                    onClick={() => setLocationType('pin')}
                    className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                      locationType === 'pin'
                        ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                        : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                    }`}
                    title={t('tagsPage.form.locationTypes.pinTitle')}
                  >
                    <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                      <path
                        fillRule="evenodd"
                        d="M9.69 18.933l.003.001C9.89 19.02 10 19 10 19s.11.02.308-.066l.002-.001.006-.003.018-.008a5.741 5.741 0 00.281-.14c.186-.096.446-.24.757-.433.62-.384 1.445-.966 2.274-1.765C15.302 15.957 17 13.514 17 10c0-3.866-3.582-7-8-7S2 6.134 2 10c0 3.514 1.698 5.957 3.355 7.584a13.731 13.731 0 002.273 1.765 11.842 11.842 0 00.757.433 5.766 5.766 0 00.282.14l.018.008.006.003zM10 11.25a1.25 1.25 0 100-2.5 1.25 1.25 0 000 2.5z"
                        clipRule="evenodd"
                      />
                    </svg>
                    {t('tagsPage.form.locationTypes.pinTitle')}
                  </button>

                  {/* Radius */}
                  <button
                    type="button"
                    onClick={() => setLocationType('circle')}
                    className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                      locationType === 'circle'
                        ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                        : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                    }`}
                    title={t('tagsPage.form.locationTypes.circleTitle')}
                  >
                    <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                      <path
                        fillRule="evenodd"
                        d="M 10 18a8 8 0 100-16 8 8 0 000 16zm0-2a6 6 0 100-12 6 6 0 000 12z"
                        clipRule="evenodd"
                      />
                    </svg>
                    {t('tagsPage.form.locationTypes.circleTitle')}
                  </button>

                  {/* Polygon */}
                  <button
                    type="button"
                    onClick={() => setLocationType('polygon')}
                    className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                      locationType === 'polygon'
                        ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                        : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                    }`}
                    title={t('tagsPage.form.locationTypes.polygonTitle')}
                  >
                    <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                      <path
                        fillRule="evenodd"
                        d="M3 3a1 1 0 000 2h1.22l.305 1.222a.997.997 0 00.01.042l1.358 5.43-.893.892C3.74 12.846 4.632 14 6 14h11a1 1 0 100-2H6.414l1-1H14a1 1 0 00.894-.553l3-6A1 1 0 0017 3H3z"
                        clipRule="evenodd"
                      />
                    </svg>
                    {t('tagsPage.form.locationTypes.polygonTitle')}
                  </button>
                </div>
              </div>

              {/* ZoneEditor appears only for radius or polygon */}
              {(locationType === 'circle' || locationType === 'polygon') && (
                <div className="border-t border-neutral-200 dark:border-neutral-800 pt-3">
                  <p className="text-xs text-neutral-500 dark:text-neutral-400 mb-2">
                    {locationType === 'circle' ? t('tagsPage.form.circleHint') : t('tagsPage.form.polygonHint')}
                  </p>
                  <ZoneEditor
                    value={{
                      ...zoneData,
                      mode: locationType === 'polygon' ? 'polygon' : 'circle',
                    }}
                    onChange={z => {
                      setZoneData(z)
                      // Basis-Koordinaten aus Zone-Mittelpunkt ableiten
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
                    }}
                    enableHoles
                    hideModeSwitcher
                  />
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {/* Actions */}
      <div className="flex items-center gap-2 pt-1">
        <button
          type="submit"
          disabled={isPending || (!isSystemTag && !name.trim())}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {tag ? t('tagsPage.form.save') : t('tagsPage.form.create')}
        </button>
        <button
          type="button"
          onClick={onCancel}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('common.cancel')}
        </button>
      </div>

      {errorMsg && (
        <p className="text-sm text-red-600 dark:text-red-400">{t('tagsPage.form.error', { message: errorMsg })}</p>
      )}
    </form>
  )
}

// ---------------------------------------------------------------------------
// TagActivitiesPanel
// ---------------------------------------------------------------------------

function TagActivitiesPanel({ tag, onClose }: { tag: Tag; onClose: () => void }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const { data: activities, isLoading } = useQuery({
    queryKey: ['tag-activities', tag.id],
    queryFn: () => fetchTagActivities(tag.id),
  })

  const unassignMut = useMutation({
    mutationFn: (activityId: string) => unassignActivitiesFromTag(tag.id, [activityId]),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tag-activities', tag.id] })
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    },
  })

  return (
    <tr>
      <td
        colSpan={4}
        className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/40 border-b border-neutral-100 dark:border-neutral-800"
      >
        <div className="flex items-center justify-between mb-2">
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {t('tagsPage.activities.assigned')}
          </span>
          <button
            onClick={onClose}
            className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
          >
            {t('common.close')}
          </button>
        </div>

        {isLoading ? (
          <p className="text-xs text-neutral-400">{t('tagsPage.activities.loading')}</p>
        ) : !activities || activities.length === 0 ? (
          <p className="text-xs text-neutral-400">{t('tagsPage.activities.empty')}</p>
        ) : (
          <div className="space-y-1 max-h-64 overflow-y-auto">
            {activities.map((act: TagActivity) => (
              <div
                key={act.id}
                className="flex items-center justify-between gap-2 px-2 py-1.5 rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-800/50 group"
              >
                <div className="flex items-center gap-2 min-w-0">
                  <Link
                    to={`/activities/${act.id}`}
                    className="text-xs font-medium text-neutral-800 dark:text-neutral-200 hover:text-accent-DEFAULT truncate"
                  >
                    {displayActivityTitle(act, sportLabel(act.sport_type))}
                  </Link>
                  {act.started_at && (
                    <span className="text-xs text-neutral-400 flex-shrink-0">
                      {fmtDateCompact(act.started_at, act.timezone)}
                    </span>
                  )}
                </div>
                <button
                  onClick={() => unassignMut.mutate(act.id)}
                  disabled={unassignMut.isPending}
                  className="opacity-0 group-hover:opacity-100 p-1 rounded text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-all cursor-pointer disabled:cursor-not-allowed disabled:opacity-50 flex-shrink-0"
                  title={t('tagsPage.activities.removeFromTag')}
                >
                  <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                    <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                  </svg>
                </button>
              </div>
            ))}
          </div>
        )}
      </td>
    </tr>
  )
}

// ---------------------------------------------------------------------------
// Delete tag modal (fail-closed impact disclosure)
// ---------------------------------------------------------------------------

function DeleteTagModal({ tag, onClose }: { tag: Tag; onClose: () => void }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const deleteImpactQuery = useQuery({
    queryKey: ['tag-delete-impact', tag.id],
    queryFn: () => getTagDeleteImpact(tag.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })

  const deleteMut = useMutation({
    mutationFn: deleteTag,
    onSuccess: () => {
      invalidateTagLifecycleQueries(queryClient)
      onClose()
    },
  })

  const impact = deleteImpactQuery.isSuccess ? deleteImpactQuery.data : undefined
  const isImpactLoading = deleteImpactQuery.isLoading || deleteImpactQuery.isFetching
  const canConfirmDelete = deleteImpactQuery.isSuccess && !deleteImpactQuery.isFetching && !deleteMut.isPending
  const handleClose = () => {
    if (!deleteMut.isPending) onClose()
  }

  return (
    <ModalShell
      ariaLabel={t('tagsPage.deleteDialog.title')}
      onClose={handleClose}
      maxWidth="max-w-md"
      className="flex flex-col max-h-[90dvh] w-[calc(100vw-2rem)] mx-4 gap-4"
    >
      <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 shrink-0">
        {t('tagsPage.deleteDialog.title')}
      </h3>

      <div className="min-h-0 flex-1 overflow-y-auto space-y-4">
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('tagsPage.deleteDialog.confirmPrefix')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(tag.color || '#f3f4f6')}
          >
            {displayTagName(tag, t)}
          </span>{' '}
          {t('tagsPage.deleteDialog.confirmSuffix')}
        </p>

        {isImpactLoading && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.deleteDialog.loadingImpact')}</p>
        )}

        {deleteImpactQuery.isError && !deleteImpactQuery.isFetching && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 flex items-center justify-between gap-3"
          >
            <span>{t('tagsPage.deleteDialog.impactError')}</span>
            <button
              type="button"
              onClick={() => void deleteImpactQuery.refetch()}
              className="px-2.5 py-1 rounded-md text-xs font-medium border border-red-300 dark:border-red-700 hover:bg-red-100 dark:hover:bg-red-900/40 transition-colors cursor-pointer shrink-0"
            >
              {t('common.retry')}
            </button>
          </div>
        )}

        {impact && !deleteImpactQuery.isFetching && (
          <div className="space-y-2 text-sm">
            <ul className="space-y-1 text-neutral-700 dark:text-neutral-300">
              {impact.activity_assignments > 0 && (
                <li>{t('tagsPage.deleteDialog.impactAssignments', { count: impact.activity_assignments })}</li>
              )}
              {impact.has_zone && <li>{t('tagsPage.deleteDialog.impactZone')}</li>}
              {impact.route_links > 0 && (
                <li>{t('tagsPage.deleteDialog.impactRoutes', { count: impact.route_links })}</li>
              )}
              {impact.removal_history > 0 && (
                <li>{t('tagsPage.deleteDialog.impactRemovals', { count: impact.removal_history })}</li>
              )}
            </ul>
            {impact.automation_rule_refs > 0 && (
              <p
                role="alert"
                className="rounded-lg border px-3 py-2 bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
              >
                {t('tagsPage.deleteDialog.impactRulesWarning', { count: impact.automation_rule_refs })}
              </p>
            )}
          </div>
        )}

        {deleteMut.isError && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {deleteMut.error instanceof Error ? deleteMut.error.message : t('tagsPage.deleteDialog.deleteFailed')}
          </p>
        )}
      </div>

      <div className="flex items-center justify-end gap-3 shrink-0">
        <button
          type="button"
          onClick={handleClose}
          disabled={deleteMut.isPending}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onClick={() => deleteMut.mutate(tag.id)}
          disabled={!canConfirmDelete}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-red-600 hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {deleteMut.isPending ? t('tagsPage.deleteDialog.deleting') : t('tagsPage.delete')}
        </button>
      </div>
    </ModalShell>
  )
}

// ---------------------------------------------------------------------------
// Merge tags preview modal
// ---------------------------------------------------------------------------

function MergeTagsModal({
  sourceTag,
  targetTag,
  onClose,
  onMerged,
  onUnexpectedError,
}: {
  sourceTag: Tag
  targetTag: Tag
  onClose: () => void
  onMerged: (survivingTag: Tag) => void
  onUnexpectedError: (err: unknown) => void
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [mergeConflict, setMergeConflict] = useState<TagMergeConflictResult | null>(null)

  const mergePreviewQuery = useQuery({
    queryKey: ['tag-merge-preview', targetTag.id, sourceTag.id],
    queryFn: () => getTagMergePreview(targetTag.id, sourceTag.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })

  const mergeMut = useMutation({
    mutationFn: ({ targetId, sourceId }: { targetId: string; sourceId: string }) => mergeTags(targetId, sourceId),
    onSuccess: result => {
      if (result && 'status' in result && result.status === 'conflict') {
        setMergeConflict(result)
        void mergePreviewQuery.refetch()
        return
      }
      const survivingTag = result as Tag
      invalidateTagLifecycleQueries(queryClient)
      onMerged(survivingTag)
    },
    onError: (err: unknown) => {
      onUnexpectedError(err)
    },
  })

  const preview = mergePreviewQuery.isSuccess ? mergePreviewQuery.data : undefined
  const blockedReason = mergeConflict?.reason ?? preview?.blocked_reason ?? null
  const conflictingRules =
    (mergeConflict?.conflicting_rules?.length ? mergeConflict.conflicting_rules : preview?.conflicting_rules) ?? []
  const isBlocked = Boolean(blockedReason) || conflictingRules.length > 0
  const isPreviewLoading = mergePreviewQuery.isLoading || mergePreviewQuery.isFetching
  const canConfirmMerge =
    mergePreviewQuery.isSuccess && !mergePreviewQuery.isFetching && !mergeMut.isPending && !isBlocked
  const closeMergeModal = () => {
    if (mergeMut.isPending) return
    onClose()
  }

  return (
    <ModalShell
      ariaLabel={t('tagsPage.merge.modalTitle')}
      onClose={closeMergeModal}
      maxWidth="max-w-lg"
      className="flex flex-col max-h-[90dvh] w-[calc(100vw-2rem)] mx-4 gap-4"
    >
      <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 shrink-0">
        {t('tagsPage.merge.modalTitle')}
      </h3>

      <div className="min-h-0 flex-1 overflow-y-auto space-y-4">
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('tagsPage.merge.modalIntoPrefix')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(sourceTag.color || '#f3f4f6')}
          >
            {displayTagName(sourceTag, t)}
          </span>{' '}
          {t('tagsPage.merge.modalIntoMiddle')}{' '}
          <span
            className="inline-block px-2 py-0.5 rounded-full text-xs font-medium"
            style={getTagBadgeStyle(targetTag.color || '#f3f4f6')}
          >
            {displayTagName(targetTag, t)}
          </span>
          {t('tagsPage.merge.modalIntoSuffix')}
        </p>

        {isPreviewLoading && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.merge.loadingPreview')}</p>
        )}

        {mergePreviewQuery.isError && !mergePreviewQuery.isFetching && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 flex items-center justify-between gap-3"
          >
            <span>{t('tagsPage.merge.previewError')}</span>
            <button
              type="button"
              onClick={() => void mergePreviewQuery.refetch()}
              className="px-2.5 py-1 rounded-md text-xs font-medium border border-red-300 dark:border-red-700 hover:bg-red-100 dark:hover:bg-red-900/40 transition-colors cursor-pointer shrink-0"
            >
              {t('common.retry')}
            </button>
          </div>
        )}

        {preview && !mergePreviewQuery.isFetching && (
          <div className="space-y-3 text-sm">
            <ul className="space-y-1 text-neutral-700 dark:text-neutral-300">
              <li>{t('tagsPage.merge.previewStats.transferable', { count: preview.transferable_assignments })}</li>
              {preview.already_present_assignments > 0 && (
                <li>
                  {t('tagsPage.merge.previewStats.alreadyPresent', { count: preview.already_present_assignments })}
                </li>
              )}
              {preview.route_links > 0 && (
                <li>{t('tagsPage.merge.previewStats.routes', { count: preview.route_links })}</li>
              )}
            </ul>

            {preview.discarded_assignments > 0 && (
              <p
                role="alert"
                className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
              >
                {t('tagsPage.merge.previewStats.discarded', { count: preview.discarded_assignments })}
              </p>
            )}

            {(preview.source_has_zone || preview.target_has_zone) && (
              <p className="rounded-lg border px-3 py-2 text-sm bg-neutral-50 dark:bg-neutral-800/50 border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300">
                {preview.source_has_zone && preview.target_has_zone
                  ? t('tagsPage.merge.zoneNotice.targetKept')
                  : preview.source_has_zone
                    ? t('tagsPage.merge.zoneNotice.sourceMoved')
                    : t('tagsPage.merge.zoneNotice.targetUnaffected')}
              </p>
            )}

            {preview.affected_rules.length > 0 && (
              <div className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200 space-y-1">
                <p>{t('tagsPage.merge.affectedRulesWarning', { count: preview.affected_rules.length })}</p>
                <ul className="list-disc pl-5 space-y-0.5 max-h-48 overflow-y-auto">
                  {preview.affected_rules.map(rule => (
                    <li key={rule.id}>{rule.name}</li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        )}

        {isBlocked && (
          <div
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200 space-y-1"
          >
            <p>
              {blockedReason === 'source_is_system'
                ? t('tagsPage.merge.sourceIsSystem')
                : blockedReason === 'source_has_rule' || blockedReason === 'referenced_by_rule'
                  ? t('tagsPage.merge.referencedByRule')
                  : t('tagsPage.merge.ruleConflictBlocked')}
            </p>
            {conflictingRules.length > 0 && (
              <ul className="list-disc pl-5 space-y-0.5 max-h-48 overflow-y-auto">
                {conflictingRules.map(rule => (
                  <li key={rule.id}>
                    <span className="font-medium">{rule.name}</span>:{' '}
                    {t(`tagsPage.merge.conflictReasons.${rule.reason}`, {
                      defaultValue: t('tagsPage.merge.conflictReasons.unknown'),
                    })}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
      </div>

      <div className="flex items-center justify-end gap-3 pt-2 shrink-0">
        <button
          type="button"
          onClick={closeMergeModal}
          disabled={mergeMut.isPending}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onClick={() => mergeMut.mutate({ targetId: targetTag.id, sourceId: sourceTag.id })}
          disabled={!canConfirmMerge}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {mergeMut.isPending ? t('tagsPage.merge.merging') : t('tagsPage.merge.confirmMerge')}
        </button>
      </div>
    </ModalShell>
  )
}

// ---------------------------------------------------------------------------
// Main page
// ---------------------------------------------------------------------------

export default function TagsPage() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const location = useLocation()
  const [showForm, setShowForm] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null)
  // Track whether the current editingId came from a URL ?edit= param (needs auto-scroll)
  const [urlEditId, setUrlEditId] = useState<string | null>(null)
  const editFormRef = useRef<HTMLDivElement>(null)

  // Open edit form when navigated to with ?edit=<tagId>
  useEffect(() => {
    const params = new URLSearchParams(location.search)
    const editId = params.get('edit')
    if (editId) {
      setEditingId(editId)
      setUrlEditId(editId)
      setShowForm(false)
    }
  }, [location.search])

  const [expandedActivitiesId, setExpandedActivitiesId] = useState<string | null>(null)

  // Scroll to the edit form after it becomes visible (tags loaded + editingId set via URL).
  // No dependency array: runs after every render so it catches the moment editFormRef becomes
  // available (after the tags query resolves and the form div is mounted in the DOM).
  // The setUrlEditId(null) guard ensures it only scrolls once.
  useEffect(() => {
    if (urlEditId && editingId === urlEditId && editFormRef.current) {
      editFormRef.current.scrollIntoView({ behavior: 'smooth', block: 'start' })
      setUrlEditId(null)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  })

  const { openModal } = useModal()

  // --- Merge state ---
  const [mergeSourceId, setMergeSourceId] = useState<string>('')
  const [mergeTargetId, setMergeTargetId] = useState<string>('')
  const [mergePreviewOpen, setMergePreviewOpen] = useState(false)
  const [mergeSuccess, setMergeSuccess] = useState<string | null>(null)

  const { data: tags, isLoading } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
  })

  const deleteOrphanMut = useMutation({
    mutationFn: (name: string) => deleteOrphanTag(name),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    },
  })

  // Auto-seed default tags on first load (creates Rundtour, weather tags etc.)
  const hasSeed = useRef(false)
  useEffect(() => {
    if (hasSeed.current) return
    hasSeed.current = true
    seedDefaultTags()
      .then(() => {
        queryClient.invalidateQueries({ queryKey: ['tags'] })
      })
      .catch(() => {
        /* ignore */
      })
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('tagsPage.loading')}</div>
  }

  const allTags = tags ?? []
  const categoryLabel = (category?: string | null) => t(`tagsPage.categories.${tagCategoryKey(category)}`)
  const tagToDelete = deleteConfirmId ? allTags.find(tag => tag.id === deleteConfirmId) : undefined
  const mergeSrc = mergeSourceId ? allTags.find(tag => tag.id === mergeSourceId) : undefined
  const mergeTgt = mergeTargetId ? allTags.find(tag => tag.id === mergeTargetId) : undefined

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-3">
          <Link
            to="/workshop"
            className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
          >
            {t('tagsPage.backToWorkshop')}
          </Link>
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('tagsPage.title')}</h1>
        </div>
        <div className="flex items-center gap-3">
          <Link
            to="/workshop/rules?new=1"
            className="px-4 py-2 rounded-lg text-sm font-medium text-accent-DEFAULT border border-accent-DEFAULT hover:bg-accent-DEFAULT/10 dark:hover:bg-accent-DEFAULT/15 transition-colors"
          >
            {t('tagsPage.createRule')}
          </Link>
          <button
            onClick={() => {
              setShowForm(true)
              setEditingId(null)
            }}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors cursor-pointer"
          >
            {t('tagsPage.createTag')}
          </button>
        </div>
      </div>

      {/* Create form */}
      {showForm && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">{t('tagsPage.newTag')}</h2>
          <TagForm
            key="new"
            onSave={() => {
              setShowForm(false)
              setEditingId(null)
            }}
            onCancel={() => {
              setShowForm(false)
              setEditingId(null)
            }}
          />
        </div>
      )}

      {/* Tags list */}
      {allTags.filter(t => t.category !== 'orphan').length > 0 ? (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
          <table className="w-full text-sm">
            <thead>
              <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
                <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.tag')}
                </th>
                <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.category')}
                </th>
                <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.activities')}
                </th>
                <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                  {t('tagsPage.table.actions')}
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
              {allTags
                .filter(t => t.category !== 'orphan')
                .map(tag => (
                  <Fragment key={tag.id}>
                    <tr
                      className={`group even:bg-neutral-50/50 dark:even:bg-neutral-800/20 ${
                        editingId === tag.id ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : ''
                      }`}
                    >
                      <td className="px-4 py-3">
                        <div className="flex items-center gap-2">
                          <span
                            className="inline-block px-2.5 py-1 rounded-full text-xs font-medium"
                            style={getTagBadgeStyle(tag.color || '#f3f4f6')}
                          >
                            {displayTagName(tag, t)}
                          </span>
                          {(tag.has_automation || tag.is_auto) && (
                            <span
                              className="text-xs text-neutral-400 dark:text-neutral-500"
                              title={t('tagsPage.autoAssignedTitle')}
                            >
                              auto
                            </span>
                          )}
                          {tag.lat != null && (
                            <span
                              className="text-xs text-accent-DEFAULT"
                              title={t('tagsPage.locationTitle', {
                                lat: tag.lat?.toFixed(4),
                                lng: tag.lng?.toFixed(4),
                              })}
                            >
                              📍
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="px-4 py-3 text-neutral-500 dark:text-neutral-400">
                        {categoryLabel(tag.category)}
                      </td>
                      <td className="px-4 py-3 text-right tabular-nums">
                        {tag.activity_count > 0 ? (
                          <button
                            onClick={() => setExpandedActivitiesId(expandedActivitiesId === tag.id ? null : tag.id)}
                            className="text-sm text-accent-DEFAULT hover:underline cursor-pointer tabular-nums"
                            title={t('tagsPage.activities.showManage')}
                          >
                            {tag.activity_count}
                          </button>
                        ) : (
                          <span className="text-neutral-700 dark:text-neutral-300">{tag.activity_count}</span>
                        )}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="flex items-center justify-end gap-1.5 opacity-0 group-hover:opacity-100 transition-opacity">
                          <button
                            type="button"
                            onClick={() => {
                              setShowForm(false)
                              setEditingId(tag.id)
                            }}
                            className="p-1.5 rounded-md text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                            title={t('tagsPage.edit')}
                          >
                            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                              <path d="M2.695 14.763l-1.262 3.154a.5.5 0 00.65.65l3.155-1.262a4 4 0 001.343-.885L17.5 5.5a2.121 2.121 0 00-3-3L3.58 13.42a4 4 0 00-.885 1.343z" />
                            </svg>
                          </button>
                          <Link
                            to={`/workshop/rules?new=1&tag_id=${encodeURIComponent(tag.id)}&tag_name=${encodeURIComponent(tag.name)}`}
                            className="p-1.5 rounded-md text-neutral-400 hover:text-accent-DEFAULT hover:bg-accent-DEFAULT/10 dark:hover:bg-accent-DEFAULT/15 transition-colors"
                            title={t('tagsPage.createRule')}
                          >
                            <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                              <path
                                fillRule="evenodd"
                                d="M3.25 3A2.25 2.25 0 001 5.25v9.5A2.25 2.25 0 003.25 17h9.5A2.25 2.25 0 0015 14.75v-9.5A2.25 2.25 0 0012.75 3h-9.5zM4 5.25a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 5.75v-.5zm0 3a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 8.75v-.5zm.75 2.25a.75.75 0 00-.75.75v.5c0 .414.336.75.75.75h3.5a.75.75 0 00.75-.75v-.5a.75.75 0 00-.75-.75h-3.5z"
                                clipRule="evenodd"
                              />
                              <path d="M 16.5 9.5a3.5 3.5 0 11-7 0 3.5 3.5 0 017 0zm-3-1.75a.5.5 0 00-1 0v1.25H11.25a.5.5 0 000 1H12.5v1.25a.5.5 0 001 0V10h1.25a.5.5 0 000-1H13.5V7.75z" />
                            </svg>
                          </Link>
                          {!tag.is_system && (
                            <button
                              type="button"
                              onClick={() => setDeleteConfirmId(tag.id)}
                              className="p-1.5 rounded-md text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
                              title={t('tagsPage.delete')}
                            >
                              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                                <path
                                  fillRule="evenodd"
                                  d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 4c.84 0 1.673.025 2.5.075V3.75c0-.69-.56-1.25-1.25-1.25h-2.5c-.69 0-1.25.56-1.25 1.25v.325C8.327 4.025 9.16 4 10 4zM8.58 7.72a.75.75 0 00-1.5.06l.3 7.5a.75.75 0 101.5-.06l-.3-7.5zm4.34.06a.75.75 0 10-1.5-.06l-.3 7.5a.75.75 0 101.5.06l.3-7.5z"
                                  clipRule="evenodd"
                                />
                              </svg>
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                    {(expandedActivitiesId === tag.id || editingId === tag.id) && (
                      <TagActivitiesPanel tag={tag} onClose={() => setExpandedActivitiesId(null)} />
                    )}
                  </Fragment>
                ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="text-center py-16 text-neutral-400">{t('tagsPage.empty')}</div>
      )}

      {/* Full edit form below table (single keyed editor instance) */}
      {editingId !== null &&
        (() => {
          const editingTag = allTags.find(tag => tag.id === editingId)
          if (!editingTag) return null
          return (
            <div ref={editFormRef} className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
              <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
                {t('tagsPage.editTagPrefix')}{' '}
                <span style={{ color: editingTag.color }}>{displayTagName(editingTag, t)}</span>
              </h2>
              <TagForm
                key={editingTag.id}
                tag={editingTag}
                onSave={() => setEditingId(null)}
                onCancel={() => setEditingId(null)}
              />
            </div>
          )
        })()}

      {/* Merge tags */}
      {allTags.length >= 2 && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('tagsPage.merge.title')}</h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tagsPage.merge.description')}</p>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="block text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-1">
                {t('tagsPage.merge.sourceLabel')}
              </label>
              <select
                aria-label={t('tagsPage.merge.sourceLabel')}
                value={mergeSourceId}
                onChange={e => {
                  setMergeSourceId(e.target.value)
                  setMergeSuccess(null)
                }}
                className="w-full px-2.5 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
              >
                <option value="">{t('tagsPage.merge.chooseSource')}</option>
                {allTags
                  .filter(tag => tag.category !== 'orphan' && !tag.is_system && tag.id !== mergeTargetId)
                  .map(tag => (
                    <option key={tag.id} value={tag.id}>
                      {displayTagName(tag, t)}
                    </option>
                  ))}
              </select>
              <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-1">{t('tagsPage.merge.systemHint')}</p>
            </div>
            <div>
              <label className="block text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-1">
                {t('tagsPage.merge.targetLabel')}
              </label>
              <select
                aria-label={t('tagsPage.merge.targetLabel')}
                value={mergeTargetId}
                onChange={e => {
                  setMergeTargetId(e.target.value)
                  setMergeSuccess(null)
                }}
                className="w-full px-2.5 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
              >
                <option value="">{t('tagsPage.merge.chooseTarget')}</option>
                {allTags
                  .filter(tag => tag.category !== 'orphan' && tag.id !== mergeSourceId)
                  .map(tag => (
                    <option key={tag.id} value={tag.id}>
                      {displayTagName(tag, t)}
                    </option>
                  ))}
              </select>
            </div>
          </div>

          {mergeSrc && mergeTgt && (
            <div className="rounded-lg bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-800 px-4 py-3 text-sm text-amber-800 dark:text-amber-200">
              {t('tagsPage.merge.previewPrefix')}{' '}
              <span className="font-semibold" style={{ color: mergeSrc.color }}>
                {displayTagName(mergeSrc, t)}
              </span>{' '}
              {t('tagsPage.merge.previewMiddle')}{' '}
              <span className="font-semibold" style={{ color: mergeTgt.color }}>
                {displayTagName(mergeTgt, t)}
              </span>{' '}
              {t('tagsPage.merge.previewAssigned')}{' '}
              <span className="font-semibold" style={{ color: mergeSrc.color }}>
                {displayTagName(mergeSrc, t)}
              </span>{' '}
              {t('tagsPage.merge.previewDeleted')}
            </div>
          )}

          {mergeSuccess && <p className="text-sm text-emerald-600 dark:text-emerald-400">{mergeSuccess}</p>}

          <button
            type="button"
            onClick={() => {
              if (!mergeSourceId || !mergeTargetId) return
              setMergeSuccess(null)
              setMergePreviewOpen(true)
            }}
            disabled={!mergeSourceId || !mergeTargetId || mergeSourceId === mergeTargetId}
            className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {t('tagsPage.merge.merge')}
          </button>
        </div>
      )}
      {/* Orphan tags: tag names in activities but not in tags table */}
      {allTags.filter(t => t.category === 'orphan').length > 0 && (
        <div className="border border-amber-200 dark:border-amber-800 rounded-xl p-6 space-y-4">
          <div>
            <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
              {t('tagsPage.orphans.title')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">{t('tagsPage.orphans.description')}</p>
          </div>
          <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
            <table className="w-full text-sm">
              <thead>
                <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
                  <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.tag')}
                  </th>
                  <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.activities')}
                  </th>
                  <th className="text-right px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
                    {t('tagsPage.table.actions')}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
                {allTags
                  .filter(t => t.category === 'orphan')
                  .map(tag => (
                    <tr key={`orphan-${tag.name}`} className="group even:bg-neutral-50/50 dark:even:bg-neutral-800/20">
                      <td className="px-4 py-3">
                        <span
                          className="inline-block px-2.5 py-1 rounded-full text-xs font-medium"
                          style={{ backgroundColor: '#9CA3AF', color: '#FFFFFF' }}
                        >
                          {displayTagName(tag, t)}
                        </span>
                      </td>
                      <td className="px-4 py-3 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                        {tag.activity_count}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="flex items-center justify-end gap-1.5 opacity-0 group-hover:opacity-100 transition-opacity">
                          <button
                            onClick={() => deleteOrphanMut.mutate(tag.name)}
                            disabled={deleteOrphanMut.isPending}
                            className="px-2.5 py-1 rounded-md text-xs font-medium text-red-600 dark:text-red-400 border border-red-200 dark:border-red-800 hover:bg-red-50 dark:hover:bg-red-950/30 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                            title={t('tagsPage.orphans.removeFromAll')}
                          >
                            {t('tagsPage.remove')}
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Merge preview modal */}
      {mergePreviewOpen && mergeSrc && mergeTgt && (
        <MergeTagsModal
          sourceTag={mergeSrc}
          targetTag={mergeTgt}
          onClose={() => setMergePreviewOpen(false)}
          onMerged={survivingTag => {
            setMergePreviewOpen(false)
            setMergeSuccess(t('tagsPage.merge.success', { tag: displayTagName(survivingTag, t) }))
            setMergeSourceId('')
            setMergeTargetId('')
          }}
          onUnexpectedError={err => {
            const msg = err instanceof Error ? err.message : t('tagsPage.unknownError')
            setMergePreviewOpen(false)
            openModal({
              title: t('tagsPage.merge.failedTitle'),
              message: t('tagsPage.form.error', { message: msg }),
              buttons: [{ label: t('common.confirm'), variant: 'default', onClick: () => {} }],
            })
            setMergeSuccess(null)
          }}
        />
      )}

      {/* Delete confirm dialog */}
      {tagToDelete && <DeleteTagModal tag={tagToDelete} onClose={() => setDeleteConfirmId(null)} />}
    </div>
  )
}
