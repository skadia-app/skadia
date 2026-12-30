import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { addGroupMember, createRecordingGroup, mergeRecordingGroups } from '@/api/recordingGroups'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'

const GROUP_LINK = 'recording-group-link'

/** Keep the latest link accessible after the card itself disappears. */
export function useGroupLink() {
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const navigate = useNavigate()
  return (id: string, title: string, message?: string) => {
    clearGroup(GROUP_LINK)
    addToast({
      type: 'success',
      group: GROUP_LINK,
      title,
      message,
      duration: 0,
      action: {
        label: t('workshopOperations.duplicateReview.viewGroup'),
        onClick: () => navigate(`/activities/group/${id}`),
      },
    })
  }
}

export function useGroupRecordings() {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const showGroup = useGroupLink()
  const [isGrouping, setIsGrouping] = useState(false)

  async function run<T extends { id: string }>(
    action: () => Promise<T>,
    activityIds: string[],
    onChanged?: () => Promise<void>,
  ): Promise<T> {
    setIsGrouping(true)
    let recordingGroupId: string | undefined
    let changed = false
    try {
      const group = await action()
      recordingGroupId = group.id
      return group
    } catch (error) {
      changed = error instanceof ApiError && error.json?.code === 'groups_changed'
      throw error
    } finally {
      // The dialog joins the same request and checks its response directly.
      invalidateAfterFusion(queryClient, { recordingGroupId, regroupedIds: activityIds })
      if (changed && onChanged) await onChanged()
      else await queryClient.refetchQueries({ queryKey: ['fusion-queue'], type: 'active' }, { cancelRefetch: false })
      setIsGrouping(false)
    }
  }

  async function group(action: () => Promise<{ id: string }>, activityIds: string[]) {
    try {
      const saved = await run(action, activityIds)
      showGroup(saved.id, t('fusionGroupContext.toasts.grouped'))
    } catch (err) {
      const text = recordingGroupErrorText(
        err,
        t,
        err instanceof ApiError && err.status === 409 && !err.json?.code
          ? {
              title: t('fusionGroupContext.toasts.alreadyInOtherGroupTitle'),
              message: t('fusionGroupContext.toasts.alreadyInOtherGroupMessage'),
            }
          : { title: t('fusionGroupContext.toasts.groupFailedTitle') },
        { title: t('groupMerge.busy') },
      )
      addToast({ type: 'error', ...text, duration: 0 })
    }
  }

  return {
    isGrouping,
    createGroup: (activityIds: string[]) => group(() => createRecordingGroup(activityIds), activityIds),
    joinGroup: (groupId: string, activityId: string, confirmed: string[]) =>
      group(async () => {
        await addGroupMember(groupId, activityId, confirmed)
        return { id: groupId }
      }, [activityId, ...confirmed]),
    mergeGroups: (target: string, source: string, activityIds: string[], onChanged: () => Promise<void>) =>
      run(() => mergeRecordingGroups(target, source, activityIds), activityIds, onChanged),
  }
}
