import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import { createTag, updateTag, upsertTagZone, deleteTagZone, type Tag } from '@/api/tags'
import { getTagTextColor } from '@/lib/tagUtils'
import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'
import { invalidateTagLifecycleQueries } from './invalidateTagLifecycleQueries'
import { useTagLocation } from './useTagLocation'

export const colorPalette = [
  { color: '#f97316', labelKey: 'orange' },
  { color: '#3b82f6', labelKey: 'blue' },
  { color: '#10b981', labelKey: 'green' },
  { color: '#8b5cf6', labelKey: 'purple' },
  { color: '#f43f5e', labelKey: 'pink' },
  { color: '#06b6d4', labelKey: 'cyan' },
  { color: '#eab308', labelKey: 'yellow' },
  { color: '#6b7280', labelKey: 'gray' },
]

export function useTagForm(tag: Tag | undefined, onSave: () => void) {
  const queryClient = useQueryClient()
  const isSystemTag = Boolean(tag?.is_system)
  const [name, setName] = useState(tag?.name ?? '')
  // The picker only produces hex colors; a stored value that is not one starts as the default.
  const [color, setColor] = useState(() => (tag ? safeCssColor(tag.color, DEFAULT_TAG_COLOR) : colorPalette[0].color))
  const [description, setDescription] = useState(tag?.description ?? '')
  const [createdTagId, setCreatedTagId] = useState<string | null>(null)

  const location = useTagLocation(tag)
  const { isLocationTag, locationLat, locationLng, locationType, zoneData } = location

  const createMut = useMutation({
    mutationFn: async () => {
      const lat = isLocationTag && locationLat ? parseFloat(locationLat) : undefined
      const lng = isLocationTag && locationLng ? parseFloat(locationLng) : undefined
      const payload = {
        name: name.trim(),
        color,
        text_color: getTagTextColor(color),
        description: description.trim() || undefined,
        lat: isLocationTag ? (lat ?? null) : undefined,
        lng: isLocationTag ? (lng ?? null) : undefined,
      }
      const newTag = createdTagId
        ? await updateTag(createdTagId, {
            ...payload,
            description: description.trim(),
            lat: isLocationTag ? (lat ?? null) : null,
            lng: isLocationTag ? (lng ?? null) : null,
          })
        : await createTag(payload)
      // Remember the persisted tag before the separate zone request can fail.
      setCreatedTagId(newTag.id)
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      // Save zone if applicable
      if (isLocationTag && locationType !== 'pin' && zoneData) {
        await upsertTagZone(newTag.id, {
          zone_type: zoneData.mode,
          center: zoneData.mode === 'circle' ? zoneData.center : undefined,
          radius_m: zoneData.mode === 'circle' ? zoneData.radiusM : undefined,
          polygon: zoneData.mode === 'polygon' && zoneData.polygon ? JSON.stringify(zoneData.polygon) : undefined,
        })
      } else if (createdTagId) {
        // A failed zone response may still have persisted its zone.
        try {
          await deleteTagZone(createdTagId)
        } catch (error) {
          if (!(error instanceof ApiError) || error.status !== 404) throw error
        }
      }
      return newTag
    },
    onSuccess: () => {
      invalidateTagLifecycleQueries(queryClient)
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
          } catch (error) {
            if (!(error instanceof ApiError) || error.status !== 404) throw error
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

  return {
    isSystemTag,
    isCreating: !tag && !createdTagId,
    name,
    setName,
    color,
    setColor,
    description,
    setDescription,
    location,
    isPending,
    errorMsg,
    handleSubmit,
  }
}
