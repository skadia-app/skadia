import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getMe } from '@/api/auth'
import { refusalDetail } from '@/api/client'
import { isImportedLift, publishSegment, type Segment } from '@/api/segments'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import { useZoneConfirmation } from './useZoneConfirmation'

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
  const askAboutZone = useZoneConfirmation()
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: getMe, staleTime: 60_000 })

  const publishMut = useMutation({
    mutationFn: ({ segmentId, confirmed }: PublishRequest) =>
      confirmed ? publishSegment(segmentId, { privacyZoneConfirmed: true }) : publishSegment(segmentId),
    onSuccess: (data, { segmentId }) => {
      addToast({
        type: 'success',
        title: t('segmentDetail.toasts.publishSuccessTitle'),
        message: data.run_id ? t('segmentDetail.toasts.publishSuccessMessage') : undefined,
      })
      qc.invalidateQueries({ queryKey: ['segment', segmentId] })
      qc.invalidateQueries({ queryKey: ['segments'] })
    },
    onError: (error, { segmentId }) => {
      if (askAboutZone(error, () => publishMut.mutate({ segmentId, confirmed: true }))) return
      addToast({
        type: 'error',
        title: t('segmentDetail.toasts.publishFailed'),
        message: refusalDetail(error),
        duration: 0,
      })
    },
  })

  function askToPublish(segment: Pick<Segment, 'id' | 'created_by' | 'segment_type' | 'osm_lift_id'>) {
    const isForeignAdmin = me?.is_admin && segment.created_by !== me.user_id
    openModal({
      title: t('segmentDetail.modals.publishTitle'),
      message: isImportedLift(segment)
        ? t('segmentDetail.modals.publishLiftMessage')
        : isForeignAdmin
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

  /** Admins manage lifts from map data; every other segment is published by its owner. */
  function canPublish(segment: Pick<Segment, 'created_by' | 'segment_type' | 'osm_lift_id'>) {
    if (!me) return false
    return segment.created_by === me.user_id || (!!me.is_admin && isImportedLift(segment))
  }

  return { askToPublish, canPublish, isPublishing: publishMut.isPending }
}
