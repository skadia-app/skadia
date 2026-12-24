import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { listActivityPhotos, type ActivityPhoto } from '@/api/activityPhotos'
import type { TagActivity } from '@/api/tags'

/** Photos are read per recording, one request each. The gallery has no photos of the recordings beyond this limit. */
const MAX_PHOTO_REQUESTS = 100

/**
 * The recordings whose photos the gallery shows, in the order of the list.
 * Every activity comes with its own first; the other recordings and parts that
 * carry the tag fill up what the limit leaves.
 */
function photoActivityIds(activities: TagActivity[]): string[] {
  const own = activities.map(act => act.id)
  const wanted = new Set(
    [...new Set([...own, ...activities.flatMap(act => act.tagged_activity_ids)])].slice(0, MAX_PHOTO_REQUESTS),
  )
  const ordered = new Set(activities.flatMap(act => [act.id, ...act.tagged_activity_ids]))
  return [...ordered].filter(id => wanted.has(id))
}

/** The photos of activities with a tag. `activities` must keep its identity while it is unchanged. */
export function useTaggedPhotos(activities: TagActivity[]): ActivityPhoto[] {
  const queryClient = useQueryClient()
  const [photos, setPhotos] = useState<ActivityPhoto[]>([])

  useEffect(() => {
    if (activities.length === 0) {
      setPhotos([])
      return
    }
    let cancelled = false
    Promise.all(
      photoActivityIds(activities).map(id =>
        queryClient
          .fetchQuery({ queryKey: ['activity-photos', id], queryFn: () => listActivityPhotos(id) })
          .catch((): ActivityPhoto[] => []),
      ),
    ).then(results => {
      if (!cancelled) setPhotos(results.flat())
    })
    return () => {
      cancelled = true
    }
  }, [activities, queryClient])

  return photos
}
