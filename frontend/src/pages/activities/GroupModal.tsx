import type { TFunction } from 'i18next'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, apiClient } from '@/api/client'
import { ModalShell } from '@/components/ui/ModalShell'

function groupingError(error: unknown, t: TFunction) {
  if (!(error instanceof ApiError)) return String(error)
  switch (error.json?.code) {
    case 'activity_in_recording_group':
      return t('activities.groupModal.severalRecordings')
    case 'release_recordings':
      return t('activities.groupModal.releaseFirst')
    case 'independent_fusions':
      return t('activities.groupModal.independentFusions')
    case 'fusion_source':
      return t('activities.groupModal.source')
    case 'fusion_busy':
      return t('groupMerge.busy')
    case 'groups_changed':
      return t('recordingCards.changed')
    case 'activity_has_legs':
      return t('activities.groupModal.alreadyMultisport')
    default:
      return t('activities.groupModal.error', { status: error.status, message: error.body })
  }
}

export function GroupModal({
  activityIds,
  hasFusion,
  onClose,
  onGrouped,
}: {
  activityIds: string[]
  hasFusion: boolean
  onClose: () => void
  onGrouped: (parentId: string) => void
}) {
  const { t } = useTranslation()
  const heading = useId()
  const field = useId()
  const [title, setTitle] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function handleCreate() {
    if (loading) return
    setLoading(true)
    setError(null)
    try {
      const parent = await apiClient<{ id: string }>('/activities/group', {
        method: 'POST',
        body: {
          activity_ids: activityIds,
          title: title.trim() || t('activities.groupModal.defaultTitle'),
        },
      })
      onGrouped(parent.id)
    } catch (e) {
      setError(groupingError(e, t))
    } finally {
      setLoading(false)
    }
  }

  return (
    <ModalShell
      onClose={() => {
        if (!loading) onClose()
      }}
      ariaLabelledBy={heading}
      maxWidth="max-w-sm"
      className="w-[calc(100%-2rem)] max-h-[calc(100dvh-2rem)] overflow-y-auto space-y-4 wrap-anywhere"
    >
      <h2 id={heading} className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
        {t('activities.groupModal.title')}
      </h2>
      <p className="text-sm text-neutral-500 dark:text-neutral-400">
        {t('activities.groupModal.description', { count: activityIds.length })}
      </p>
      {hasFusion && (
        <p className="text-sm text-neutral-700 dark:text-neutral-300">{t('activities.groupModal.fusion')}</p>
      )}
      <div>
        <label htmlFor={field} className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
          {t('activities.groupModal.nameLabel')}
        </label>
        <input
          type="text"
          value={title}
          onChange={e => setTitle(e.target.value)}
          placeholder={t('activities.groupModal.namePlaceholder')}
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT"
          onKeyDown={e => {
            if (e.key === 'Enter') handleCreate()
          }}
          id={field}
          disabled={loading}
        />
      </div>
      {error && <p className="text-xs text-red-600 dark:text-red-400">{error}</p>}
      <div className="flex flex-wrap gap-2 justify-end pt-1">
        <button
          disabled={loading}
          onClick={onClose}
          className="px-4 py-2 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
        >
          {t('activities.groupModal.cancel')}
        </button>
        <button
          onClick={handleCreate}
          disabled={loading}
          className="px-4 py-2 text-sm rounded-lg bg-accent-DEFAULT hover:bg-accent-600 text-white font-medium disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {loading ? t('activities.groupModal.creating') : t('activities.groupModal.create')}
        </button>
      </div>
    </ModalShell>
  )
}
