import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { addGroupMember, createRecordingGroup } from '@/api/recordingGroups'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'

/**
 * Puts activities into a recording group. Both actions refresh the affected
 * lists, report a failure as a toast, and tell whether they succeeded. They
 * end, and `isGrouping` with them, when a visible fusion queue is up to date:
 * before that it still lists the pair, and grouping it again would fail.
 */
export function useGroupRecordings() {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [isGrouping, setIsGrouping] = useState(false)

  async function run(action: () => Promise<string>, activityIds: string[]): Promise<boolean> {
    setIsGrouping(true)
    let grouped = false
    try {
      const recordingGroupId = await action()
      grouped = true
      invalidateAfterFusion(queryClient, { recordingGroupId, regroupedIds: activityIds })
    } catch (err) {
      // The list was probably out of date.
      invalidateAfterFusion(queryClient, { regroupedIds: activityIds })
      const text = recordingGroupErrorText(err, t, {
        title: t('fusionGroupContext.toasts.groupFailedTitle'),
        message: err instanceof Error ? err.message : t('common.unknownError'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
    }
    // Waits for the request that the invalidation has started.
    await queryClient.refetchQueries({ queryKey: ['fusion-queue'], type: 'active' }, { cancelRefetch: false })
    setIsGrouping(false)
    return grouped
  }

  return {
    isGrouping,
    /** Creates a group; the automatic rule chooses its primary recording. */
    createGroup: (activityIds: string[]) => run(async () => (await createRecordingGroup(activityIds)).id, activityIds),
    joinGroup: (groupId: string, activityId: string) =>
      run(async () => {
        await addGroupMember(groupId, activityId)
        return groupId
      }, [activityId]),
  }
}
