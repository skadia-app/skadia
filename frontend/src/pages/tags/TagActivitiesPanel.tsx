import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fetchTagActivities, unassignActivitiesFromTag, type Tag, type TagActivity } from '@/api/tags'
import { fmtDateCompact, fmtNumber } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { invalidateAfterTagAssignment } from '@/lib/tagInvalidation'
import { activitiesWithTagPath } from '@/lib/tagUtils'
import { sportLabel } from '@/lib/sportTaxonomy'

/** The server sends no more rows than this. */
const MAX_ACTIVITIES = 50

export function TagActivitiesPanel({ tag, onClose }: { tag: Tag; onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()

  const {
    data: activities,
    isLoading,
    isLoadingError,
  } = useQuery({
    queryKey: ['tag-activities', tag.id],
    queryFn: () => fetchTagActivities(tag.id),
  })

  const unassignMut = useMutation({
    mutationFn: (activityIds: string[]) => unassignActivitiesFromTag(tag.id, activityIds),
    onSettled: () => invalidateAfterTagAssignment(queryClient),
  })
  const limited = activities?.length === MAX_ACTIVITIES && tag.activity_count > MAX_ACTIVITIES

  return (
    <tr>
      <td
        colSpan={4}
        className="px-2 sm:px-4 py-3 bg-neutral-50 dark:bg-neutral-900/40 border-b border-neutral-100 dark:border-neutral-800"
      >
        {/* Takes the width of the table instead of widening it, so that long titles are cut off. */}
        <div className="w-0 min-w-full">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 mb-2">
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {t('tagsPage.activities.assigned')}
            </span>
            {limited && (
              <span className="text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
                {t('tagsPage.activities.limited', {
                  shown: fmtNumber(activities.length, {}, i18n.language),
                  total: fmtNumber(tag.activity_count, {}, i18n.language),
                })}
              </span>
            )}
            <Link
              to={activitiesWithTagPath(tag.id)}
              className="ml-auto text-xs text-accent-DEFAULT hover:underline pointer-coarse:py-2"
            >
              {t('tagsPage.activities.showInList')}
            </Link>
            <button
              onClick={onClose}
              className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer pointer-coarse:py-2"
            >
              {t('common.close')}
            </button>
          </div>

          {isLoading ? (
            <p className="text-xs text-neutral-400">{t('tagsPage.activities.loading')}</p>
          ) : isLoadingError ? (
            <p className="text-xs text-red-600 dark:text-red-400">{t('tagsPage.activities.loadError')}</p>
          ) : !activities || activities.length === 0 ? (
            <p className="text-xs text-neutral-400">{t('tagsPage.activities.empty')}</p>
          ) : (
            <div className="space-y-1 max-h-64 overflow-y-auto">
              {activities.map((act: TagActivity) => {
                const removeLabel =
                  act.tagged_activity_ids.length > 1
                    ? t('tagsPage.activities.removeFromAll')
                    : t('tagsPage.activities.removeFromTag')
                return (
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
                      onClick={() => unassignMut.mutate(act.tagged_activity_ids)}
                      disabled={unassignMut.isPending}
                      id={`remove-tag-${tag.id}-${act.id}`}
                      aria-label={removeLabel}
                      aria-labelledby={`remove-tag-${tag.id}-${act.id} tagged-${tag.id}-${act.id}`}
                      className="opacity-0 group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:enabled:opacity-100 p-1 pointer-coarse:-my-1.5 pointer-coarse:p-3 rounded text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-all cursor-pointer disabled:cursor-not-allowed disabled:opacity-50 flex-shrink-0"
                      title={removeLabel}
                    >
                      <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                        <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                      </svg>
                    </button>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </td>
    </tr>
  )
}
