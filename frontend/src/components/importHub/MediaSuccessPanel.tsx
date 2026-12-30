import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { MediaUploadResult, MediaUploadResultItem } from '@/api/importQueue'
import { importReasonLabel } from '@/lib/importDiagnostics'
import { mediaFailureReason } from './uploadRun'
import { CheckIcon } from './icons'

function MediaResultIcon({ item }: { item: MediaUploadResultItem }) {
  const className = 'w-3.5 h-3.5 shrink-0 mt-0.5'
  if (item.status === 'assigned' && item.activity_id) {
    return <CheckIcon className={`${className} text-green-500`} />
  }
  if (item.status === 'duplicate') return <CheckIcon className={`${className} text-neutral-400`} />
  const color =
    item.status === 'queued' ? 'bg-orange-400' : item.status === 'skipped_limit_reached' ? 'bg-amber-500' : 'bg-red-500'
  return <span className={`${className} rounded-full ${color} inline-block`} />
}

const MEDIA_STATUS_LABELS: Partial<Record<MediaUploadResultItem['status'], string>> = {
  queued: 'importHub.media.status.queued',
  duplicate: 'importHub.media.status.duplicate',
  skipped_limit_reached: 'importHub.media.status.limitReached',
}

function MediaResultItem({ item }: { item: MediaUploadResultItem }) {
  const { t } = useTranslation()
  const assigned = item.status === 'assigned' && item.activity_id
  const statusKey = MEDIA_STATUS_LABELS[item.status]
  return (
    <div className="flex items-start gap-2 text-xs">
      <MediaResultIcon item={item} />
      <span className="text-neutral-600 dark:text-neutral-300 truncate">
        <span className="font-medium">{item.filename}</span>
        {assigned ? ' → ' : ' – '}
        {assigned ? (
          <Link to={`/activities/${item.activity_id}`} className="text-accent-DEFAULT hover:underline">
            {item.activity_title || t('importHub.openActivity')}
          </Link>
        ) : statusKey ? (
          t(statusKey)
        ) : (
          importReasonLabel(mediaFailureReason(item), t)
        )}
      </span>
    </div>
  )
}

const MEDIA_GROUPS: {
  key: string
  statuses: MediaUploadResultItem['status'][]
  color: string
  limit?: number
}[] = [
  { key: 'assigned', statuses: ['assigned'], color: 'text-green-700 dark:text-green-400' },
  { key: 'queued', statuses: ['queued'], color: 'text-orange-600 dark:text-orange-400', limit: 3 },
  { key: 'duplicates', statuses: ['duplicate'], color: 'text-neutral-500 dark:text-neutral-400', limit: 3 },
  { key: 'skipped', statuses: ['skipped_limit_reached'], color: 'text-amber-600 dark:text-amber-400', limit: 3 },
  { key: 'failed', statuses: ['storage_quota_exceeded', 'error'], color: 'text-red-600 dark:text-red-400', limit: 3 },
]

export function MediaSuccessPanel({
  result,
  onReset,
  onGoToQueue,
}: {
  result: MediaUploadResult
  onReset: () => void
  onGoToQueue: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-800/50 px-3 py-3 space-y-2">
      {MEDIA_GROUPS.map(group => {
        const items = result.results.filter(item => group.statuses.includes(item.status))
        if (items.length === 0) return null
        const visible = items.slice(0, group.limit)
        return (
          <div key={group.key} className="space-y-1">
            <p className={`text-xs font-semibold ${group.color}`}>
              {t(`importHub.media.${group.key}`, { count: items.length })}
            </p>
            {visible.map((item, index) => (
              <MediaResultItem key={index} item={item} />
            ))}
            {items.length > visible.length && (
              <p className="text-xs text-neutral-500">
                {t('importHub.media.more', { count: items.length - visible.length })}
              </p>
            )}
            {group.key === 'queued' && (
              <button onClick={onGoToQueue} className="cursor-pointer text-xs text-accent-DEFAULT hover:underline">
                {t('importHub.media.openQueue')}
              </button>
            )}
          </div>
        )
      })}
      <button
        onClick={onReset}
        className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
      >
        {t('importHub.uploadMore')}
      </button>
    </div>
  )
}
