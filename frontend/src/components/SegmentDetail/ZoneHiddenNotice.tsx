import { useMutation, useQueryClient } from '@tanstack/react-query'
import { EyeOff } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { refusalDetail } from '@/api/client'
import { updateSegment } from '@/api/segments'
import { useToast } from '@/lib/toast'

/** Tells the owner that a private zone made the segment private, and lets them decide. */
export function ZoneHiddenNotice({
  segmentId,
  state,
  onShare,
}: {
  segmentId: string
  state?: string
  onShare: () => void
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()

  const keepPrivateMut = useMutation({
    mutationFn: () => updateSegment(segmentId, { visibility: 'private', ...(state ? { state } : {}) }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['segment', segmentId] })
      queryClient.invalidateQueries({ queryKey: ['segments'] })
    },
    onError: error => {
      queryClient.invalidateQueries({ queryKey: ['segment', segmentId] })
      addToast({
        type: 'error',
        title: t('segmentDetail.zoneHidden.keepPrivateFailed'),
        message: refusalDetail(error),
        duration: 0,
      })
    },
  })

  return (
    <div className="flex flex-col gap-3 rounded-lg border border-amber-300 bg-amber-50 p-3 text-sm text-amber-800 sm:flex-row sm:items-center dark:border-amber-700 dark:bg-amber-950/30 dark:text-amber-300">
      <div className="flex flex-1 items-start gap-2">
        <EyeOff aria-hidden className="mt-0.5 h-4 w-4 flex-shrink-0" />
        <p>{t('segmentDetail.zoneHidden.message')}</p>
      </div>
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          onClick={onShare}
          disabled={keepPrivateMut.isPending}
          className="cursor-pointer rounded-lg border border-amber-400 px-3 py-1.5 text-xs font-medium hover:bg-amber-100 disabled:opacity-50 dark:border-amber-700 dark:hover:bg-amber-900/40 transition-colors"
        >
          {t('segmentDetail.zoneHidden.share')}
        </button>
        <button
          type="button"
          onClick={() => keepPrivateMut.mutate()}
          disabled={keepPrivateMut.isPending}
          className="cursor-pointer rounded-lg border border-amber-400 px-3 py-1.5 text-xs font-medium hover:bg-amber-100 disabled:opacity-50 dark:border-amber-700 dark:hover:bg-amber-900/40 transition-colors"
        >
          {t('segmentDetail.zoneHidden.keepPrivate')}
        </button>
      </div>
    </div>
  )
}
