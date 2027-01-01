import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { ActivityPhoto } from '@/api/activityPhotos'
import { fetchTagActivities, type Tag, type TagActivity } from '@/api/tags'
import { useAuthImage } from '@/hooks/useAuthImage'
import { useTaggedPhotos } from './useTaggedPhotos'

const NO_ACTIVITIES: TagActivity[] = []

/** What the details of a location tag show, and the state of their gallery. */
export function useLocationTagDetails(tag: Tag) {
  const {
    data: tagActivities = NO_ACTIVITIES,
    isLoading: tagActivitiesLoading,
    isLoadingError: tagActivitiesFailed,
  } = useQuery({
    queryKey: ['tag-activities', tag.id],
    queryFn: () => fetchTagActivities(tag.id),
  })
  const coverImageBlobUrl = useAuthImage(tag.cover_file_id ? `/tags/${tag.id}/cover` : undefined)
  const tagPhotos = useTaggedPhotos(tagActivities)
  const [tagGalleryOpen, setTagGalleryOpen] = useState(false)
  const [tagGallerySelectMode, setTagGallerySelectMode] = useState(false)
  const [tagLightboxPhoto, setTagLightboxPhoto] = useState<ActivityPhoto | null>(null)

  return {
    tagActivities,
    tagActivitiesLoading,
    tagActivitiesFailed,
    coverImageBlobUrl,
    tagPhotos,
    tagGalleryOpen,
    setTagGalleryOpen,
    tagGallerySelectMode,
    setTagGallerySelectMode,
    tagLightboxPhoto,
    setTagLightboxPhoto,
  }
}
