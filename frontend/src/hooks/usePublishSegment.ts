import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { refusalDetail } from '@/api/client'
import { publishSegment, type Segment } from '@/api/segments'
import { useModal } from '@/lib/modal'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'
import { useToast } from '@/lib/toast'

interface PublishRequest {
  segmentId: string
  confirmed?: boolean
}

/**
 * Publishes a segment after asking the user, and asks again when a privacy zone
 * needs a confirmation. The flow continues when the calling component is gone.
 */
export function usePublishSegment() {
  const qc = useQueryClient()
  const { t } = useTranslation()
  const { openModal } = useModal()
  const { addToast } = useToast()
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: getMe, staleTime: 60_000 })

  const publishMut = useMutation({
    mutationFn: ({ segmentId, confirmed }: PublishRequest) =>
      confirmed ? publishSegment(segmentId, { sourceActivityPublishConfirmed: true }) : publishSegment(segmentId),
    onSuccess: (_data, { segmentId }) => {
      addToast({
        type: 'success',
        title: t('segmentDetail.toasts.publishSuccessTitle'),
        message: t('segmentDetail.toasts.publishSuccessMessage'),
      })
      qc.invalidateQueries({ queryKey: ['segment', segmentId] })
      qc.invalidateQueries({ queryKey: ['segments'] })
    },
    onError: (error, { segmentId }) => {
      if (isPublishPrivacyConfirmationError(error)) {
        openModal({
          title: t('segmentDetail.modals.privacyTitle'),
          message: t('segmentDetail.modals.privacyMessage'),
          buttons: [
            { label: t('common.cancel'), variant: 'default', onClick: () => {} },
            {
              label: t('segmentDetail.modals.publishAnyway'),
              variant: 'destructive',
              onClick: () => publishMut.mutate({ segmentId, confirmed: true }),
            },
          ],
        })
        return
      }
      addToast({
        type: 'error',
        title: t('segmentDetail.toasts.publishFailed'),
        message: refusalDetail(error),
        duration: 0,
      })
    },
  })

  function askToPublish(segment: Pick<Segment, 'id' | 'created_by'>) {
    const isForeignAdmin = me?.is_admin && segment.created_by !== me.user_id
    openModal({
      title: t('segmentDetail.modals.publishTitle'),
      message: isForeignAdmin
        ? t('segmentDetail.modals.publishAdminMessage')
        : t('segmentDetail.modals.publishMessage'),
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        {
          label: t('segmentDetail.actions.publish'),
          variant: 'destructive',
          onClick: () => publishMut.mutate({ segmentId: segment.id }),
        },
      ],
    })
  }

  return { askToPublish, isPublishing: publishMut.isPending }
}
