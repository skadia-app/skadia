import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { dissolveRecordingGroup } from '@/api/recordingGroups'
import type { RecordingGroup } from '@/api/types'
import ConfirmModal from '@/components/ConfirmModal'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'

interface DissolveGroupDialogProps {
  group: Pick<RecordingGroup, 'id' | 'members'>
  /** The group is gone and the affected lists are refreshing. */
  onDissolved: () => void
  onClose: () => void
}

/**
 * Asks before a recording group is dissolved, and dissolves it. A failure is
 * reported as a toast and leaves the dialog open. What follows a success is up
 * to the page.
 */
export default function DissolveGroupDialog({ group, onDissolved, onClose }: DissolveGroupDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const members = group.members ?? []

  const dissolve = useMutation({
    mutationFn: () => dissolveRecordingGroup(group.id),
    onSuccess: () => {
      invalidateAfterFusion(queryClient, { regroupedIds: members.map(m => m.activity_id) })
      onDissolved()
    },
    onError: err => {
      const text = recordingGroupErrorText(err, t, {
        title: t('workshopOperations.recordingGroup.toasts.groupDissolveFailed'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
    },
  })

  return (
    <ConfirmModal
      title={t('workshopOperations.recordingGroup.dissolveQuestion')}
      message={
        members.some(m => m.is_fused)
          ? t('workshopOperations.recordingGroup.dissolveWithFusion')
          : t('workshopOperations.recordingGroup.dissolveWithoutFusion')
      }
      confirmLabel={t('workshopOperations.recordingGroup.confirmDissolveYes')}
      isPending={dissolve.isPending}
      onConfirm={() => dissolve.mutate()}
      onClose={() => {
        if (!dissolve.isPending) onClose()
      }}
    />
  )
}
