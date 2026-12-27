import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { AlertTriangle } from 'lucide-react'
import { Spinner } from '@/components/ui/Spinner'
import { formatList } from '@/lib/format'
import { formatVersionInstant } from '@/lib/segmentVersionPeriod'
import { FIELD_LABELS } from './SegmentChangeQuestion'
import type { ConflictDetails } from './segmentEdits'

export interface ConflictNoticeBannerProps {
  details?: ConflictDetails
  /** Optional custom body text shown instead of the default kept-edits line. */
  message?: string
  reloading: boolean
  reloadError: boolean
  onRetry: () => void
}

export function ConflictNoticeBanner({ details, message, reloading, reloadError, onRetry }: ConflictNoticeBannerProps) {
  const { t } = useTranslation()
  const notice = useRef<HTMLDivElement>(null)
  useEffect(() => notice.current?.focus(), [])

  return (
    <div
      ref={notice}
      tabIndex={-1}
      role="alert"
      className="flex items-start gap-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
    >
      <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden />
      <div className="min-w-0 flex-1 space-y-1">
        <p className="font-medium">{t('segmentEdit.conflict.title')}</p>
        {reloading ? (
          <p className="flex items-center gap-1.5 text-xs">
            <Spinner />
            {t('common.loading')}
          </p>
        ) : reloadError ? (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span>{t('segmentEdit.conflict.reloadFailed')}</span>
            <button
              type="button"
              onClick={onRetry}
              className="cursor-pointer font-medium text-accent-DEFAULT hover:underline"
            >
              {t('common.retry')}
            </button>
          </div>
        ) : (
          <div className="space-y-1 text-xs">
            {details?.start && (
              <p>
                {t('segmentEdit.conflict.newStart', {
                  date: formatVersionInstant(details.start, [], { alwaysShowTime: true }),
                })}
              </p>
            )}
            {details?.start === null && <p>{t('segmentEdit.conflict.fromBeginning')}</p>}
            {details?.resetVersion && (
              <p>{t('segmentEdit.conflict.resetVersion', { field: t('segmentEdit.fields.newVersion') })}</p>
            )}
            <p>{message ?? t('segmentEdit.conflict.keptEdits')}</p>
            {details?.dropped?.length ? (
              <p>
                {t('segmentEdit.conflict.dropped', {
                  fields: formatList(details.dropped.map(key => t(FIELD_LABELS[key]))),
                })}
              </p>
            ) : null}
          </div>
        )}
      </div>
    </div>
  )
}
