import { useRef, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { listMapPhotos, type MapPhotoEntry } from '@/api/activityPhotos'
import { apiDownload } from '@/api/client'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import { isSupportedLanguage, localeForLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import type { MapRef } from './mapRef'
import { fmtDateTimeSeconds } from '@/lib/format'

export function usePhotoMarkers(mapRef: MapRef, styleVersion: number, showPhotos: boolean, paused = false) {
  const [selectedPhoto, setSelectedPhoto] = useState<MapPhotoEntry | null>(null)
  const photoMarkersRef = useRef<maplibregl.Marker[]>([])
  // Map Photos
  const { data: mapPhotos = [] } = useQuery({
    queryKey: ['map-photos'],
    queryFn: listMapPhotos,
    enabled: showPhotos,
  })
  // Photo Markers
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    // Remove old photo markers
    photoMarkersRef.current.forEach(m => m.remove())
    photoMarkersRef.current = []

    if (!showPhotos || mapPhotos.length === 0) return

    mapPhotos.forEach(photo => {
      const el = document.createElement('div')
      el.style.cssText = `
        width: 48px; height: 48px;
        border-radius: 4px;
        border: 2px solid white;
        box-shadow: 0 2px 4px rgba(0,0,0,0.3);
        overflow: hidden;
        cursor: pointer;
        background: #333;
      `
      const img = document.createElement('img')
      img.style.cssText = 'width: 100%; height: 100%; object-fit: cover;'
      apiDownload(photo.thumb_url)
        .then(({ blob }) => {
          const blobUrl = URL.createObjectURL(blob)
          img.src = blobUrl
          img.addEventListener('load', () => URL.revokeObjectURL(blobUrl), { once: true })
        })
        .catch(() => {
          /* thumbnail load failed — marker shows background color */
        })
      el.appendChild(img)

      el.addEventListener('click', e => {
        e.stopPropagation()
        setSelectedPhoto(photo)
      })

      const marker = new maplibregl.Marker({ element: el }).setLngLat([photo.lng, photo.lat]).addTo(map)

      photoMarkersRef.current.push(marker)
    })

    return () => {
      photoMarkersRef.current.forEach(m => m.remove())
      photoMarkersRef.current = []
    }
  }, [showPhotos, mapPhotos, styleVersion])
  useEffect(() => {
    for (const marker of photoMarkersRef.current) marker.getElement().inert = paused
  }, [paused, showPhotos, mapPhotos, styleVersion])
  return { selectedPhoto, setSelectedPhoto }
}

export function PhotoLightbox({ selectedPhoto, onClose }: { selectedPhoto: MapPhotoEntry; onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const activeLocale = localeForLanguage(isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE)
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/70" onClick={onClose}>
      <div
        className="bg-white dark:bg-neutral-900 rounded-xl shadow-2xl max-w-lg w-full mx-4 overflow-hidden"
        onClick={e => e.stopPropagation()}
      >
        <AuthenticatedImage
          src={selectedPhoto.thumb_url.replace('/thumb', '/preview')}
          alt={selectedPhoto.activity_title ?? t('map.locationTags.photoAlt')}
          className="w-full object-contain max-h-96"
        />
        <div className="p-4">
          {selectedPhoto.activity_id && selectedPhoto.activity_title && (
            <a
              href={`/activities/${selectedPhoto.activity_id}`}
              className="text-sm font-medium text-accent-DEFAULT hover:underline"
            >
              {selectedPhoto.activity_title}
            </a>
          )}
          {selectedPhoto.taken_at && (
            <p className="text-xs text-neutral-500 mt-1">
              {fmtDateTimeSeconds(selectedPhoto.taken_at, undefined, activeLocale)}
            </p>
          )}
          <button
            onClick={onClose}
            className="mt-3 w-full text-xs text-neutral-400 hover:text-neutral-600 cursor-pointer"
          >
            {t('common.close')}
          </button>
        </div>
      </div>
    </div>
  )
}
