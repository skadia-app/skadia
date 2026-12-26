import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { addGroupMember, createRecordingGroup, mergeRecordingGroups } from '@/api/recordingGroups'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'

/**
 * Keep every answer locked until the visible queue has reloaded. Grouping
 * one pair can settle others, including pairs between two entire groups.
 */
export function useGroupRecordings() {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [isGrouping, setIsGrouping] = useState(false)

  async function run<T extends { id: string }>(action: () => Promise<T>, activityIds: string[]): Promise<T> {
    setIsGrouping(true)
    let recordingGroupId: string | undefined
    try {
      const group = await action()
      recordingGroupId = group.id
      return group
    } finally {
      // A failure can mean that the groups have already changed in another tab.
      invalidateAfterFusion(queryClient, { recordingGroupId, regroupedIds: activityIds })
      await queryClient.refetchQueries({ queryKey: ['fusion-queue'], type: 'active' }, { cancelRefetch: false })
      setIsGrouping(false)
    }
  }

  async function group(action: () => Promise<{ id: string }>, activityIds: string[]): Promise<boolean> {
    try {
      await run(action, activityIds)
      return true
    } catch (err) {
      const text = recordingGroupErrorText(err, t, {
        title: t('fusionGroupContext.toasts.groupFailedTitle'),
        message: err instanceof Error ? err.message : t('common.unknownError'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
      return false
    }
  }

  return {
    isGrouping,
    /** Creates a group; the automatic rule chooses its primary recording. */
    createGroup: (activityIds: string[]) => group(() => createRecordingGroup(activityIds), activityIds),
    joinGroup: (groupId: string, activityId: string) =>
      group(async () => {
        await addGroupMember(groupId, activityId)
        return { id: groupId }
      }, [activityId]),
    // The confirmation dialog handles conflicts that require another decision.
    mergeGroups: (target: string, source: string, activityIds: string[]) =>
      run(() => mergeRecordingGroups(target, source, activityIds), activityIds),
  }
}
