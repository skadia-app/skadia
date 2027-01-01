import { useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { assignActivitiesToTag, syncTagLocation } from '@/api/tags'
import { invalidateAfterTagAssignment } from '@/lib/tagInvalidation'

interface Assignment {
  tagId: string
  activityIds: string[]
}

/** Assigns activities to a location tag, which also gives them its position. */
export function useAssignToLocationTag() {
  const queryClient = useQueryClient()
  // Stops a second submit before the pending state reaches the page.
  const sending = useRef(false)
  const refreshUnlocated = () => queryClient.invalidateQueries({ queryKey: ['unlocated-activities'] })

  const { mutate, isPending, error, reset } = useMutation({
    // Without a connection, fail at once instead of staying pending until it is back.
    networkMode: 'always',
    mutationFn: ({ tagId, activityIds }: Assignment) => assignActivitiesToTag(tagId, activityIds),
    // Also after an error: the server may have saved the assignment, or a part of it.
    onSettled: (_data, _error, { tagId }) => {
      sending.current = false
      invalidateAfterTagAssignment(queryClient)
      refreshUnlocated()
      // The activities leave the list only once they have the position of the tag.
      syncTagLocation(tagId)
        .catch(() => {})
        .then(refreshUnlocated)
    },
  })

  /** `onAssigned` is not called if the component is gone by then. */
  function assign(assignment: Assignment, onAssigned: () => void) {
    if (sending.current) return
    sending.current = true
    mutate(assignment, { onSuccess: onAssigned })
  }

  return { assign, isPending, error, reset }
}
