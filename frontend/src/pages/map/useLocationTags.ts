import { useRef, useEffect, useState, useMemo } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import {
  createTag,
  fetchTags,
  updateTag,
  mergeTags,
  syncTagLocation,
  assignActivitiesToTag,
  type Tag,
} from '@/api/tags'
import { fetchActivity, updateActivity } from '@/api/activities'
import { findNearbyLocationTag } from '@/lib/geoUtils'
import { createLocationTagPinElement } from '@/components/map/locationTagPin'
import type { MapRef } from './mapRef'

interface LocationPick {
  name: string
  color: string
  activityIDs: string[]
  dropLngLat?: { lng: number; lat: number }
}

async function createLocation({ name, color, activityIDs }: LocationPick, { lat, lng }: { lat: number; lng: number }) {
  const newTag = await createTag({ name, color, lat, lng })

  await Promise.all(
    activityIDs.map(async actId => {
      try {
        const act = await fetchActivity(actId)
        const currentTags = act.tags ?? []
        if (!currentTags.includes(newTag.name)) {
          await updateActivity(actId, { tags: [...currentTags, newTag.name] })
        }
      } catch {
        /* ignore per-activity errors */
      }
    }),
  )

  return newTag
}

function readActivityIds(e: DragEvent): string[] | null {
  const raw = e.dataTransfer?.getData('application/skadia-activities')
  if (!raw) return null
  try {
    const ids: unknown = JSON.parse(raw)
    return Array.isArray(ids) && ids.every(id => typeof id === 'string') ? ids : null
  } catch {
    return null
  }
}

export function useLocationTags(mapRef: MapRef, styleVersion: number, showLocationTags: boolean) {
  const locationTagMarkersRef = useRef<maplibregl.Marker[]>([])
  const snapMarkerRef = useRef<{ marker: maplibregl.Marker; el: HTMLElement } | null>(null)
  const snapClearTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [selectedLocationTagId, setSelectedLocationTagId] = useState<string | null>(null)
  const [tagActivitiesVersion, setTagActivitiesVersion] = useState(0)
  const [newLocationPick, setNewLocationPick] = useState<LocationPick | null>(null)
  const [showIndoorAssign, setShowIndoorAssign] = useState(false)
  const locationTagsRef = useRef<Tag[]>([])
  // Drag-to-merge: dialog state
  const [tagMergeDialog, setTagMergeDialog] = useState<{
    draggedTag: Tag
    nearbyTag: Tag
    marker: maplibregl.Marker
    originalLngLat: { lng: number; lat: number }
  } | null>(null)
  const queryClient = useQueryClient()
  const locationSyncTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map())

  // Cleanup locationSyncTimers on unmount
  useEffect(
    () => () => {
      locationSyncTimersRef.current.forEach(t => clearTimeout(t))
    },
    [],
  )
  // Location Tags
  const { data: allTags = [] } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
    enabled: true,
  })
  const locationTags = useMemo(() => allTags.filter(t => t.lat != null && t.lng != null), [allTags])
  locationTagsRef.current = locationTags

  // Derive selected tag from fresh query data to avoid stale state
  const selectedLocationTag = selectedLocationTagId
    ? (locationTags.find(t => t.id === selectedLocationTagId) ?? null)
    : null
  const updateTagLocationMutation = useMutation({
    mutationFn: ({ id, lat, lng }: { id: string; lat: number; lng: number }) => updateTag(id, { lat, lng }),
    onSuccess: updatedTag => {
      // Optimistic update already done on dragend; sync with server response
      queryClient.setQueryData<Tag[]>(['tags'], prev =>
        prev ? prev.map(t => (t.id === updatedTag.id ? updatedTag : t)) : prev,
      )
    },
  })

  const mergeTagMutation = useMutation({
    mutationFn: ({ targetId, sourceId }: { targetId: string; sourceId: string }) => mergeTags(targetId, sourceId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      setTagMergeDialog(null)
    },
  })

  async function assignToMarker(tagId: string, activityIDs: string[], inner: HTMLElement | null) {
    try {
      await assignActivitiesToTag(tagId, activityIDs)
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      syncTagLocation(tagId).catch(() => {})
      setTagActivitiesVersion(v => v + 1)
    } catch (err) {
      console.error('Failed to assign activities:', err)
    }
    setShowIndoorAssign(false)
    if (!inner) return
    // Pulse
    inner.style.transition = 'scale 0.15s ease'
    inner.style.scale = '1.5'
    setTimeout(() => {
      inner.style.scale = '1.0'
    }, 150)
    setTimeout(() => {
      inner.style.transition = ''
      inner.style.scale = ''
    }, 400)
  }
  function clearSnapNow() {
    if (snapClearTimerRef.current) {
      clearTimeout(snapClearTimerRef.current)
      snapClearTimerRef.current = null
    }
    if (snapMarkerRef.current) {
      const innerEl = snapMarkerRef.current.el.firstElementChild as HTMLElement | null
      if (innerEl) {
        innerEl.style.scale = ''
        innerEl.style.transition = ''
      }
      snapMarkerRef.current = null
    }
  }

  function scheduleSnapClear() {
    if (snapClearTimerRef.current) clearTimeout(snapClearTimerRef.current)
    snapClearTimerRef.current = setTimeout(clearSnapNow, 120)
  }

  function applySnap(markerEntry: maplibregl.Marker, markerEl: HTMLElement) {
    if (snapClearTimerRef.current) {
      clearTimeout(snapClearTimerRef.current)
      snapClearTimerRef.current = null
    }
    // Clear old snap if different marker
    if (snapMarkerRef.current && snapMarkerRef.current.el !== markerEl) {
      const prevInner = snapMarkerRef.current.el.firstElementChild as HTMLElement | null
      if (prevInner) {
        prevInner.style.scale = ''
        prevInner.style.transition = ''
      }
      snapMarkerRef.current = null
    }
    if (!snapMarkerRef.current) {
      const innerEl = markerEl.firstElementChild as HTMLElement | null
      if (innerEl) {
        innerEl.style.transition = 'scale 0.15s ease'
        innerEl.style.scale = '1.35'
      }
      snapMarkerRef.current = { marker: markerEntry, el: markerEl }
    }
  }
  // Location Tag Markers
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    // Remove old location markers
    locationTagMarkersRef.current.forEach(m => m.remove())
    locationTagMarkersRef.current = []

    if (!showLocationTags || locationTags.length === 0) return

    locationTags.forEach(tag => {
      if (tag.lat == null || tag.lng == null) return

      const { el, inner } = createLocationTagPinElement({
        id: tag.id,
        name: tag.name,
        color: tag.color,
        activity_count: tag.activity_count,
        hasZone: tag.zone != null,
      })

      el.addEventListener('click', e => {
        e.stopPropagation()
        setSelectedLocationTagId(tag.id)
      })

      const marker = new maplibregl.Marker({ element: el, draggable: true, anchor: 'bottom' })
        .setLngLat([tag.lng, tag.lat])
        .addTo(map)

      // Remember the position at drag start so we can roll back on merge-cancel
      let originalLngLat = { lng: tag.lng, lat: tag.lat }
      marker.on('dragstart', () => {
        const pos = marker.getLngLat()
        originalLngLat = { lng: pos.lng, lat: pos.lat }
      })

      marker.on('dragend', () => {
        const { lat, lng } = marker.getLngLat()

        // Check for a nearby location tag within 60 m (excluding self)
        const others = locationTagsRef.current.filter(t => t.id !== tag.id)
        const nearby = findNearbyLocationTag(lat, lng, others, 60)

        if (nearby) {
          // Show merge-confirmation dialog; do NOT save new position yet
          setTagMergeDialog({ draggedTag: tag, nearbyTag: nearby, marker, originalLngLat })
        } else {
          // Normal position update
          queryClient.setQueryData<Tag[]>(['tags'], prev =>
            prev ? prev.map(t => (t.id === tag.id ? { ...t, lat, lng } : t)) : prev,
          )
          updateTagLocationMutation.mutate({ id: tag.id, lat, lng })
          // Debounced sync (3s): transfer location_lat/location_lng to linked activities
          const existing = locationSyncTimersRef.current.get(tag.id)
          if (existing) clearTimeout(existing)
          const timer = setTimeout(() => {
            locationSyncTimersRef.current.delete(tag.id)
            syncTagLocation(tag.id).catch(() => {})
          }, 3000)
          locationSyncTimersRef.current.set(tag.id, timer)
        }
      })

      // Drop activities directly on the marker (marker sits in the DOM above the canvas,
      // so the canvas drop handler is not reached when the cursor is exactly on the pin).
      el.addEventListener('dragover', e => {
        if (!e.dataTransfer?.types.includes('application/skadia-activities')) return
        e.preventDefault()
        e.stopPropagation()
        if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'
        applySnap(marker, el)
      })
      el.addEventListener('dragleave', _e => {
        // Only clear with debounce — canvas-dragover may follow immediately.
        if (snapClearTimerRef.current) clearTimeout(snapClearTimerRef.current)
        snapClearTimerRef.current = setTimeout(() => {
          if (snapMarkerRef.current?.el === el) {
            inner.style.scale = ''
            inner.style.transition = ''
            snapMarkerRef.current = null
          }
          snapClearTimerRef.current = null
        }, 120)
      })
      el.addEventListener('drop', async e => {
        e.preventDefault()
        e.stopPropagation()
        clearSnapNow()
        const ids = readActivityIds(e)
        if (ids) await assignToMarker(tag.id, ids, inner)
      })

      locationTagMarkersRef.current.push(marker)
    })

    return () => {
      clearSnapNow()
      locationTagMarkersRef.current.forEach(m => m.remove())
      locationTagMarkersRef.current = []
    }
  }, [showLocationTags, locationTags, styleVersion])

  async function saveLocation(pick: LocationPick, coordinates: { lat: number; lng: number }) {
    try {
      const newTag = await createLocation(pick, coordinates)
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      if (pick.dropLngLat) {
        queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
        setSelectedLocationTagId(newTag.id)
      }
      syncTagLocation(newTag.id).catch(() => {})
    } catch (err) {
      console.error('Failed to create location tag:', err)
    }
    setNewLocationPick(null)
  }

  // Crosshair mode for new location tag
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    // Skip crosshair mode when in drop mode (coordinates already known)
    if (!newLocationPick || newLocationPick.dropLngLat) {
      map.getCanvas().style.cursor = ''
      return
    }
    map.getCanvas().style.cursor = 'crosshair'

    async function handleLocationClick(e: maplibregl.MapMouseEvent) {
      if (!newLocationPick) return
      const { lat, lng } = e.lngLat
      await saveLocation(newLocationPick, { lat, lng })
      map!.getCanvas().style.cursor = ''
    }

    map.on('click', handleLocationClick)
    return () => {
      map.off('click', handleLocationClick)
      map.getCanvas().style.cursor = ''
    }
  }, [newLocationPick])

  // Canvas drag listener: drag activities onto the map (indoor tagging)
  // Bind directly to the MapLibre canvas because React onDrop on the container div
  // is blocked by the canvas (MapLibre catches pointer events).
  // locationTagsRef always holds the current state (no stale closure issue).
  useEffect(() => {
    const map = mapRef.current
    if (!map) return

    const canvas = map.getCanvas()

    // Pixel radius for snap (zoom-independent)
    const SNAP_PX = 60

    function findNearbyMarkerByPixel(cursorX: number, cursorY: number): maplibregl.Marker | null {
      const map = mapRef.current
      if (!map) return null
      let nearest: maplibregl.Marker | null = null
      let nearestDist = Infinity
      for (const m of locationTagMarkersRef.current) {
        const tagId = m.getElement().dataset.tagId
        const tag = locationTagsRef.current.find(t => t.id === tagId)
        if (tag?.lat == null || tag.lng == null) continue
        const px = map.project([tag.lng, tag.lat])
        const d = Math.hypot(px.x - cursorX, px.y - cursorY)
        if (d < SNAP_PX && d < nearestDist) {
          nearest = m
          nearestDist = d
        }
      }
      return nearest
    }

    function onCanvasDragOver(e: DragEvent) {
      if (!e.dataTransfer?.types.includes('application/skadia-activities')) return
      e.preventDefault()
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'

      const rect = canvas.getBoundingClientRect()
      const cursorX = e.clientX - rect.left
      const cursorY = e.clientY - rect.top

      const markerEntry = findNearbyMarkerByPixel(cursorX, cursorY)
      if (markerEntry) {
        applySnap(markerEntry, markerEntry.getElement())
      } else {
        scheduleSnapClear()
      }
    }

    function onCanvasDragLeave() {
      scheduleSnapClear()
    }

    async function onCanvasDrop(e: DragEvent) {
      e.preventDefault()
      // Clear magnetic snap visual
      clearSnapNow()
      const activityIDs = readActivityIds(e)
      if (!activityIDs) return

      const rect = canvas.getBoundingClientRect()
      const cursorX = e.clientX - rect.left
      const cursorY = e.clientY - rect.top

      // Pixel-based snap check (zoom-independent)
      const nearbyMarker = findNearbyMarkerByPixel(cursorX, cursorY)
      if (nearbyMarker) {
        const tagId = nearbyMarker.getElement().dataset.tagId!
        await assignToMarker(tagId, activityIDs, nearbyMarker.getElement().firstElementChild as HTMLElement | null)
      } else {
        // No nearby pin → create a new location
        const lngLat = mapRef.current?.unproject([cursorX, cursorY])
        if (!lngLat) return
        setShowIndoorAssign(false)
        setNewLocationPick({
          name: '',
          color: '#f97316',
          activityIDs,
          dropLngLat: { lng: lngLat.lng, lat: lngLat.lat },
        })
      }
    }

    canvas.addEventListener('dragover', onCanvasDragOver)
    canvas.addEventListener('dragleave', onCanvasDragLeave)
    canvas.addEventListener('drop', onCanvasDrop)
    return () => {
      clearSnapNow()
      canvas.removeEventListener('dragover', onCanvasDragOver)
      canvas.removeEventListener('dragleave', onCanvasDragLeave)
      canvas.removeEventListener('drop', onCanvasDrop)
    }
  }, [])

  function cancelMerge() {
    if (!tagMergeDialog) return
    const { marker, originalLngLat } = tagMergeDialog
    marker.setLngLat([originalLngLat.lng, originalLngLat.lat])
    setTagMergeDialog(null)
  }

  return {
    showIndoorAssign,
    setShowIndoorAssign,
    picking: Boolean(newLocationPick),
    dialogOpen: Boolean(newLocationPick?.dropLngLat || tagMergeDialog || selectedLocationTag),
    indoor: {
      locationTags,
      onClose: () => setShowIndoorAssign(false),
      onPickLocation: (name: string, color: string, activityIDs: string[]) => {
        setNewLocationPick({ name, color, activityIDs })
        setShowIndoorAssign(false)
      },
      onAssigned: () => {
        queryClient.invalidateQueries({ queryKey: ['activities'] })
        queryClient.invalidateQueries({ queryKey: ['tags'] })
      },
    },
    dialogs: {
      newLocationPick,
      cancelDrop: () => setNewLocationPick(null),
      confirmDrop: (name: string, color: string) => {
        if (!newLocationPick?.dropLngLat || !name.trim()) return
        return saveLocation({ ...newLocationPick, name: name.trim(), color }, newLocationPick.dropLngLat)
      },
      tagMergeDialog,
      cancelMerge,
      mergeTagMutation,
    },
    selectedLocationTag,
    tagActivitiesVersion,
    closePopup: () => setSelectedLocationTagId(null),
  }
}
