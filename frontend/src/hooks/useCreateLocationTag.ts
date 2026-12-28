import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createLocationTag, assignActivitiesToTag, syncTagLocation } from '../api/tags'
import { invalidateAfterTagAssignment } from '@/lib/tagInvalidation'

interface CreateLocationTagParams {
  name: string
  lat: number
  lng: number
  color?: string
  activityIds: string[]
}

export function useCreateLocationTag() {
  const qc = useQueryClient()

  return useMutation({
    mutationFn: async ({ name, lat, lng, color, activityIds }: CreateLocationTagParams) => {
      const tag = await createLocationTag({ name, color: color ?? '#EF4444', lat, lng })

      if (activityIds.length > 0) {
        await assignActivitiesToTag(tag.id, activityIds)
      }

      await syncTagLocation(tag.id)

      return tag
    },
    onSettled: () => {
      invalidateAfterTagAssignment(qc)
      qc.invalidateQueries({ queryKey: ['unlocated-activities'] })
    },
  })
}
