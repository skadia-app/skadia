import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { dissolveRecordingGroup } from '@/api/recordingGroups'
import type { GroupOverview } from '@/api/recordingGroups'
import type { RecordingGroup } from '@/api/types'
import ConfirmModal from '@/components/ConfirmModal'
import { invalidateAfterFusion } from '@/lib/fusionCacheInvalidation'
import { recordingGroupErrorText } from '@/lib/recordingGroupError'
import { useToast } from '@/lib/toast'

interface DissolveGroupDialogProps {
  group: Pick<RecordingGroup, 'id' | 'members'> | GroupOverview
  unavailable?: string
  /** The group is gone. The affected lists refresh right after this call. */
  onDissolved: () => void
  onClose: () => void
}

/**
 * Asks before a recording group is dissolved, and dissolves it. A failure is
 * reported as a toast, and the dialog stays open unless the refresh that
 * follows removes the group from the page. What follows a success is up to the
 * page.
 */
export default function DissolveGroupDialog({ group, unavailable, onDissolved, onClose }: DissolveGroupDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const members = 'recordings' in group ? group.recordings : (group.members ?? [])

  const dissolve = useMutation({
    mutationFn: () => dissolveRecordingGroup(group.id),
    onSuccess: () => onDissolved(),
    onError: err => {
      const text = recordingGroupErrorText(err, t, {
        title: t('workshopOperations.recordingGroup.toasts.groupDissolveFailed'),
      })
      addToast({ type: 'error', ...text, duration: 0 })
    },
    // Also after a failure: the group was probably out of date, or is gone already.
    onSettled: () =>
      invalidateAfterFusion(queryClient, {
        regroupedIds: members.map(m => ('activity_id' in m ? m.activity_id : m.id)),
      }),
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
      confirmDisabled={!!unavailable}
      isPending={dissolve.isPending}
      onConfirm={() => dissolve.mutate()}
      onClose={() => {
        if (!dissolve.isPending) onClose()
      }}
    >
      {unavailable && (
        <p role="status" className="text-sm">
          {unavailable}
        </p>
      )}
    </ConfirmModal>
  )
}
