import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchTagActivities, unassignActivitiesFromTag, type Tag, type TagActivity } from '@/api/tags'
import { fmtDateCompact } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { sportLabel } from '@/lib/sportTaxonomy'

export function TagActivitiesPanel({ tag, onClose }: { tag: Tag; onClose: () => void }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const { data: activities, isLoading } = useQuery({
    queryKey: ['tag-activities', tag.id],
    queryFn: () => fetchTagActivities(tag.id),
  })

  const unassignMut = useMutation({
    mutationFn: (activityId: string) => unassignActivitiesFromTag(tag.id, [activityId]),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['tag-activities', tag.id] })
      queryClient.invalidateQueries({ queryKey: ['tags'] })
      queryClient.invalidateQueries({ queryKey: ['activities'] })
      queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    },
  })

  return (
    <tr>
      <td
        colSpan={4}
        className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/40 border-b border-neutral-100 dark:border-neutral-800"
      >
        <div className="flex items-center justify-between mb-2">
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {t('tagsPage.activities.assigned')}
          </span>
          <button
            onClick={onClose}
            className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer"
          >
            {t('common.close')}
          </button>
        </div>

        {isLoading ? (
          <p className="text-xs text-neutral-400">{t('tagsPage.activities.loading')}</p>
        ) : !activities || activities.length === 0 ? (
          <p className="text-xs text-neutral-400">{t('tagsPage.activities.empty')}</p>
        ) : (
          <div className="space-y-1 max-h-64 overflow-y-auto">
            {activities.map((act: TagActivity) => (
              <div
                key={act.id}
                className="flex items-center justify-between gap-2 px-2 py-1.5 rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-800/50 group"
              >
                <div className="flex items-center gap-2 min-w-0">
                  <Link
                    id={`tagged-${tag.id}-${act.id}`}
                    to={`/activities/${act.id}`}
                    className="text-xs font-medium text-neutral-800 dark:text-neutral-200 hover:text-accent-DEFAULT truncate"
                  >
                    {displayActivityTitle(act, sportLabel(act.sport_type))}
                  </Link>
                  {act.started_at && (
                    <span className="text-xs text-neutral-400 flex-shrink-0">
                      {fmtDateCompact(act.started_at, act.timezone)}
                    </span>
                  )}
                </div>
                <button
                  onClick={() => unassignMut.mutate(act.id)}
                  disabled={unassignMut.isPending}
                  id={`remove-tag-${tag.id}-${act.id}`}
                  aria-label={t('tagsPage.activities.removeFromTag')}
                  aria-labelledby={`remove-tag-${tag.id}-${act.id} tagged-${tag.id}-${act.id}`}
                  className="opacity-0 group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:enabled:opacity-100 p-1 pointer-coarse:-my-1.5 pointer-coarse:p-3 rounded text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-all cursor-pointer disabled:cursor-not-allowed disabled:opacity-50 flex-shrink-0"
                  title={t('tagsPage.activities.removeFromTag')}
                >
                  <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                    <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                  </svg>
                </button>
              </div>
            ))}
          </div>
        )}
      </td>
    </tr>
  )
}
