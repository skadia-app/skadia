import { useRef, useEffect, useState, useMemo, useCallback } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { createLocationTag, updateTag, mergeTags, syncTagLocation, assignActivitiesToTag, type Tag } from '@/api/tags'
import { useTagList, updateListedTag, refreshTagList } from '@/hooks/useTagList'
import { DEFAULT_LOCATION_TAG_COLOR } from '@/components/LocationTagFields'
import { authSession } from '@/lib/authSession'
import { useToast } from '@/lib/toast'
import type { MapCoordinates } from '@/lib/mapCoordinates'
import { findNearbyLocationTags, LOCATION_TAG_MERGE_RADIUS_M } from '@/lib/geoUtils'
import { invalidateAfterTagAssignment, invalidateTagLifecycleQueries } from '@/lib/tagInvalidation'
import { createLocationTagPinElement } from '@/components/map/locationTagPin'
import { creationError, saveErrorText, type LocationSaveError } from './locationCreation'
import type { MapRef } from './mapRef'

interface LocationPick {
  /** Tells one pick from the next, also while the earlier one is still being saved. */
  id: number
  name: string
  color: string
  activityIDs: string[]
  dropLngLat?: MapCoordinates
  /** Set once the tag exists and only the assignment is left to do. */
  createdTagID?: string
  /** Why saving failed; a dialog that opens for the pick starts with it. */
  error?: LocationSaveError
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

export function useLocationTags(mapRef: MapRef, styleVersion: number, showLocationTags: boolean, paused = false) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [dragging, setDragging] = useState(false)
  const locationTagMarkersRef = useRef<maplibregl.Marker[]>([])
  const snapMarkerRef = useRef<{ marker: maplibregl.Marker; el: HTMLElement } | null>(null)
  const snapClearTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [selectedLocationTagId, setSelectedLocationTagId] = useState<string | null>(null)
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
  const { tags: allTags, status, partial } = useTagList()
  const [newTagPoint, setNewTagPoint] = useState<MapCoordinates | null>(null)
  const openNewTag = useCallback((point: MapCoordinates) => setNewTagPoint({ ...point }), [])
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
      updateListedTag(queryClient, updatedTag.id, { lat: updatedTag.lat, lng: updatedTag.lng })
    },
  })

  const mergeTagMutation = useMutation({
    mutationFn: ({ targetId, sourceId }: { targetId: string; sourceId: string }) => mergeTags(targetId, sourceId),
    onSuccess: () => setTagMergeDialog(null),
    // Also after an error: the server reports what fails after the merge as well.
    onSettled: () => invalidateTagLifecycleQueries(queryClient),
  })

  function refreshAfterAssignment() {
    invalidateAfterTagAssignment(queryClient)
    queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
  }

  async function assignToMarker(tagId: string, activityIDs: string[], inner: HTMLElement | null) {
    try {
      await assignActivitiesToTag(tagId, activityIDs)
      syncTagLocation(tagId).catch(() => {})
    } catch (err) {
      console.error('Failed to assign activities:', err)
    }
    refreshAfterAssignment()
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

      // The map starts marker drags on any mousedown that bubbles up from the pin.
      el.addEventListener('mousedown', e => {
        if (e.button !== 0 || e.ctrlKey) e.stopPropagation()
      })
      el.addEventListener('click', e => {
        e.stopPropagation()
        if (!paused) setSelectedLocationTagId(tag.id)
      })

      const marker = new maplibregl.Marker({ element: el, draggable: !paused, anchor: 'bottom' })
        .setLngLat([tag.lng, tag.lat])
        .addTo(map)

      locationTagMarkersRef.current.push(marker)
      if (paused) {
        el.style.pointerEvents = 'none'
        return
      }

      // By dragstart the marker already reports the first moved position.
      const originalLngLat = { lng: tag.lng, lat: tag.lat }

      marker.on('dragstart', () => setDragging(true))
      marker.on('dragend', () => {
        setDragging(false)
        const { lat, lng } = marker.getLngLat()

        const nearby = findNearbyLocationTags(lat, lng, locationTagsRef.current, LOCATION_TAG_MERGE_RADIUS_M, tag.id)[0]
          ?.tag

        if (nearby) {
          // Show merge-confirmation dialog; do NOT save new position yet
          setTagMergeDialog({ draggedTag: tag, nearbyTag: nearby, marker, originalLngLat })
        } else {
          // Normal position update
          updateListedTag(queryClient, tag.id, { lat, lng })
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
    })

    return () => {
      setDragging(false)
      clearSnapNow()
      locationTagMarkersRef.current.forEach(m => m.remove())
      locationTagMarkersRef.current = []
    }
  }, [showLocationTags, locationTags, styleVersion, paused])

  const lastPickIdRef = useRef(0)
  const savingPicksRef = useRef(new Set<number>())
  // The pick on the map right now; none once the map is left.
  const currentPickIdRef = useRef<number | null>(null)
  const currentPickId = newLocationPick?.id ?? null
  useEffect(() => {
    currentPickIdRef.current = currentPickId
    return () => {
      currentPickIdRef.current = null
    }
  }, [currentPickId])

  // The pick stays until the tag exists and has its activities, so that nothing entered is lost.
  async function saveLocation(pick: LocationPick, coordinates: MapCoordinates): Promise<LocationSaveError | null> {
    // A second click or Enter while the request is running must not create a second tag.
    if (savingPicksRef.current.has(pick.id)) return null
    savingPicksRef.current.add(pick.id)
    // Only this pick is closed or changed, never one that was made since.
    const replaceOwn = (next: LocationPick | null) =>
      setNewLocationPick(current => (current?.id === pick.id ? next : current))
    const session = authSession
    let tagID = pick.createdTagID
    try {
      tagID ??= (await createLocationTag({ name: pick.name, color: pick.color, ...coordinates })).id
      if (session !== authSession) return null
      if (pick.activityIDs.length > 0) await assignActivitiesToTag(tagID, pick.activityIDs)
    } catch (err) {
      if (session !== authSession) return null
      console.error('Failed to save location tag:', err)
      const error = tagID ? 'unassigned' : creationError(err)
      // The tag may be there, so lists and pins have to show it.
      // Some of the activities may have it too, and its place follows from them.
      if (tagID) {
        syncTagLocation(tagID).catch(() => {})
        refreshAfterAssignment()
      } else if (error === 'uncertain') refreshTagList(queryClient)
      // Its dialog is gone, so the outcome is said elsewhere.
      if (currentPickIdRef.current !== pick.id) {
        addToast({
          type: 'error',
          title: pick.name,
          message: saveErrorText(t, error, pick.activityIDs.length),
          duration: 0,
        })
      }
      // A clicked point has no dialog yet, so one opens there.
      replaceOwn({ ...pick, dropLngLat: coordinates, createdTagID: tagID, error })
      return error
    } finally {
      savingPicksRef.current.delete(pick.id)
    }
    if (session !== authSession) return null
    if (pick.dropLngLat && currentPickIdRef.current === pick.id) setSelectedLocationTagId(tagID)
    syncTagLocation(tagID).catch(() => {})
    refreshAfterAssignment()
    replaceOwn(null)
    return null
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
    if (!map || paused) return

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
          id: ++lastPickIdRef.current,
          name: '',
          color: DEFAULT_LOCATION_TAG_COLOR,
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
  }, [styleVersion, paused])

  function cancelMerge() {
    if (!tagMergeDialog) return
    const { marker, originalLngLat } = tagMergeDialog
    marker.setLngLat([originalLngLat.lng, originalLngLat.lat])
    setTagMergeDialog(null)
  }

  return {
    showIndoorAssign,
    setShowIndoorAssign,
    dragging,
    picking: Boolean(newLocationPick),
    openNewTag,
    dialogOpen: Boolean(newTagPoint || newLocationPick?.dropLngLat || tagMergeDialog || selectedLocationTag),
    indoor: {
      locationTags,
      onClose: () => setShowIndoorAssign(false),
      onPickLocation: (name: string, color: string, activityIDs: string[]) => {
        setNewLocationPick({ id: ++lastPickIdRef.current, name, color, activityIDs })
        setShowIndoorAssign(false)
      },
    },
    dialogs: {
      tagListStatus: status,
      partial,
      newTag: newTagPoint && {
        point: newTagPoint,
        locationTags,
        showLocationTags,
        close: () => setNewTagPoint(null),
        openExisting: (id: string) => {
          setNewTagPoint(null)
          setSelectedLocationTagId(id)
        },
      },
      newLocationPick,
      cancelDrop: () => setNewLocationPick(null),
      confirmDrop: async (name: string, color: string) => {
        if (!newLocationPick?.dropLngLat || !name.trim()) return null
        return saveLocation({ ...newLocationPick, name: name.trim(), color }, newLocationPick.dropLngLat)
      },
      tagMergeDialog,
      cancelMerge,
      mergeTagMutation,
    },
    selectedLocationTag,
    closePopup: () => setSelectedLocationTagId(null),
  }
}
