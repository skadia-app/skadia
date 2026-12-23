import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, apiClient } from '@/api/client'

// Group modal.
export function GroupModal({
  activityIds,
  onClose,
  onGrouped,
}: {
  activityIds: string[]
  onClose: () => void
  onGrouped: (parentId: string) => void
}) {
  const { t } = useTranslation()
  const [title, setTitle] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function handleCreate() {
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
      if (!(e instanceof ApiError)) setError(String(e))
      else if (e.json?.code === 'activity_in_recording_group') setError(t('activities.groupModal.severalRecordings'))
      else if (e.json?.code === 'activity_has_legs') setError(t('activities.groupModal.alreadyMultisport'))
      else setError(t('activities.groupModal.error', { status: e.status, message: e.body }))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4" onClick={onClose}>
      <div
        className="bg-white dark:bg-neutral-900 rounded-xl shadow-xl w-full max-w-sm p-6 space-y-4"
        onClick={e => e.stopPropagation()}
      >
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('activities.groupModal.title')}
        </h2>
        <p className="text-sm text-neutral-500 dark:text-neutral-400">
          {t('activities.groupModal.description', { count: activityIds.length })}
        </p>
        <div>
          <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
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
            autoFocus
          />
        </div>
        {error && <p className="text-xs text-red-600 dark:text-red-400">{error}</p>}
        <div className="flex gap-2 justify-end pt-1">
          <button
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
      </div>
    </div>
  )
}
