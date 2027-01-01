import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { assignActivitiesToTag, syncTagLocation } from '@/api/tags'
import { invalidateAfterTagAssignment } from '@/lib/tagInvalidation'

interface Assignment {
  /** Undefined if the chosen tag no longer exists. */
  tagId: string | undefined
  activityIds: string[]
}

/** Assigns activities to a location tag, which also gives them its position. */
export function useAssignToLocationTag() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ tagId, activityIds }: Assignment) => {
      if (!tagId) throw new Error(t('indoorAssign.errors.noLocationSelected'))
      await assignActivitiesToTag(tagId, activityIds)
    },
    onSuccess: (_, { tagId }) => {
      if (tagId) syncTagLocation(tagId).catch(() => {})
    },
    onSettled: () => {
      invalidateAfterTagAssignment(queryClient)
      queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })
    },
  })
}
