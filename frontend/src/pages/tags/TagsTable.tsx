import { Fragment } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { Tag } from '@/api/tags'
import { activitiesWithTagPath, getTagBadgeStyle } from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import { TagActivitiesPanel } from './TagActivitiesPanel'
import { fmtNumber } from '@/lib/format'

const knownTagCategoryKeys = new Set(['custom', 'system', 'weather', 'standort', 'orphan'])

function tagCategoryKey(category?: string | null): string {
  if (!category) return 'custom'
  return knownTagCategoryKeys.has(category) ? category : 'unknown'
}

function ActivityCount({ tag, onToggle }: { tag: Tag; onToggle: () => void }) {
  const { t, i18n } = useTranslation()
  if (tag.activity_count > 0) {
    return (
      <button
        onClick={onToggle}
        className="text-sm text-accent-DEFAULT hover:underline cursor-pointer tabular-nums"
        title={t('tagsPage.activities.showManage')}
      >
        {fmtNumber(tag.activity_count, {}, i18n.language)}
      </button>
    )
  }
  if (!tag.id) return <span className="text-neutral-700 dark:text-neutral-300">{tag.activity_count}</span>
  return (
    <Link
      to={activitiesWithTagPath(tag.id)}
      className="text-neutral-700 dark:text-neutral-300 underline decoration-neutral-300 dark:decoration-neutral-600 underline-offset-2 hover:text-accent-DEFAULT hover:decoration-current pointer-coarse:-m-3 pointer-coarse:p-3"
      title={t('tagsPage.activities.noneCounted')}
    >
      {tag.activity_count}
    </Link>
  )
}

interface TagsTableProps {
  tags: Tag[]
  editingId: string | null
  editingActivitiesClosed: boolean
  expandedActivitiesId: string | null
  onEdit: (id: string) => void
  onDelete: (id: string) => void
  onToggleActivities: (id: string) => void
  onCloseActivities: (id: string) => void
}

export function TagsTable({
  tags,
  editingId,
  editingActivitiesClosed,
  expandedActivitiesId,
  onEdit,
  onDelete,
  onToggleActivities,
  onCloseActivities,
}: TagsTableProps) {
  const { t } = useTranslation()
  const categoryLabel = (category?: string | null) => t(`tagsPage.categories.${tagCategoryKey(category)}`)
  const visibleTags = tags.filter(tag => tag.category !== 'orphan')
  return visibleTags.length > 0 ? (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
      <table className="w-full text-sm">
        <thead>
          <tr className="bg-neutral-50 dark:bg-neutral-900/50 border-b border-neutral-200 dark:border-neutral-800">
            <th className="text-left px-2 sm:px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('tagsPage.table.tag')}
            </th>
            <th className="hidden sm:table-cell text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('tagsPage.table.category')}
            </th>
            <th className="text-right px-2 sm:px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('tagsPage.table.activities')}
            </th>
            <th className="text-right px-2 sm:px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('tagsPage.table.actions')}
            </th>
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
          {visibleTags.map(tag => (
            <Fragment key={tag.id}>
              <tr
                className={`group even:bg-neutral-50/50 dark:even:bg-neutral-800/20 ${
                  editingId === tag.id ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : ''
                }`}
              >
                <td className="px-2 sm:px-4 py-3">
                  <div className="flex items-center gap-2">
                    <span
                      className="inline-block px-2.5 py-1 rounded-full text-xs font-medium [overflow-wrap:anywhere]"
                      style={getTagBadgeStyle(tag.color || '#f3f4f6')}
                    >
                      {displayTagName(tag, t)}
                    </span>
                    {(tag.has_automation || tag.is_auto) && (
                      <span
                        className="text-xs text-neutral-400 dark:text-neutral-500"
                        title={t('tagsPage.autoAssignedTitle')}
                      >
                        auto
                      </span>
                    )}
                    {tag.lat != null && (
                      <span
                        className="text-xs text-accent-DEFAULT"
                        title={t('tagsPage.locationTitle', {
                          lat: tag.lat?.toFixed(4),
                          lng: tag.lng?.toFixed(4),
                        })}
                      >
                        📍
                      </span>
                    )}
                  </div>
                </td>
                <td className="hidden sm:table-cell px-4 py-3 text-neutral-500 dark:text-neutral-400">
                  {categoryLabel(tag.category)}
                </td>
                <td className="px-2 sm:px-4 py-3 text-right tabular-nums">
                  <ActivityCount tag={tag} onToggle={() => onToggleActivities(tag.id)} />
                </td>
                <td className="px-2 sm:px-4 py-3 text-right">
                  <div className="flex items-center justify-end gap-1.5 pointer-coarse:-my-2 pointer-coarse:-mr-2 pointer-coarse:gap-0 pointer-coarse:[&>*]:p-3 opacity-0 group-hover:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100 transition-opacity">
                    <button
                      type="button"
                      onClick={() => onEdit(tag.id)}
                      className="p-1.5 rounded-md text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                      title={t('tagsPage.edit')}
                    >
                      <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                        <path d="M2.695 14.763l-1.262 3.154a.5.5 0 00.65.65l3.155-1.262a4 4 0 001.343-.885L17.5 5.5a2.121 2.121 0 00-3-3L3.58 13.42a4 4 0 00-.885 1.343z" />
                      </svg>
                    </button>
                    <Link
                      to={`/workshop/rules?new=1&tag_id=${encodeURIComponent(tag.id)}&tag_name=${encodeURIComponent(tag.name)}`}
                      className="p-1.5 rounded-md text-neutral-400 hover:text-accent-DEFAULT hover:bg-accent-DEFAULT/10 dark:hover:bg-accent-DEFAULT/15 transition-colors"
                      title={t('tagsPage.createRule')}
                    >
                      <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                        <path
                          fillRule="evenodd"
                          d="M3.25 3A2.25 2.25 0 001 5.25v9.5A2.25 2.25 0 003.25 17h9.5A2.25 2.25 0 0015 14.75v-9.5A2.25 2.25 0 0012.75 3h-9.5zM4 5.25a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 5.75v-.5zm0 3a.75.75 0 01.75-.75h6.5a.75.75 0 01.75.75v.5a.75.75 0 01-.75.75h-6.5A.75.75 0 014 8.75v-.5zm.75 2.25a.75.75 0 00-.75.75v.5c0 .414.336.75.75.75h3.5a.75.75 0 00.75-.75v-.5a.75.75 0 00-.75-.75h-3.5z"
                          clipRule="evenodd"
                        />
                        <path d="M 16.5 9.5a3.5 3.5 0 11-7 0 3.5 3.5 0 017 0zm-3-1.75a.5.5 0 00-1 0v1.25H11.25a.5.5 0 000 1H12.5v1.25a.5.5 0 001 0V10h1.25a.5.5 0 000-1H13.5V7.75z" />
                      </svg>
                    </Link>
                    {!tag.is_system && (
                      <button
                        type="button"
                        onClick={() => onDelete(tag.id)}
                        className="p-1.5 rounded-md text-neutral-400 hover:text-red-600 dark:hover:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
                        title={t('tagsPage.delete')}
                      >
                        <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                          <path
                            fillRule="evenodd"
                            d="M8.75 1A2.75 2.75 0 006 3.75v.443c-.795.077-1.584.176-2.365.298a.75.75 0 10.23 1.482l.149-.022.841 10.518A2.75 2.75 0 007.596 19h4.807a2.75 2.75 0 002.742-2.53l.841-10.519.149.023a.75.75 0 00.23-1.482A41.03 41.03 0 0014 4.193V3.75A2.75 2.75 0 0011.25 1h-2.5zM10 4c.84 0 1.673.025 2.5.075V3.75c0-.69-.56-1.25-1.25-1.25h-2.5c-.69 0-1.25.56-1.25 1.25v.325C8.327 4.025 9.16 4 10 4zM8.58 7.72a.75.75 0 00-1.5.06l.3 7.5a.75.75 0 101.5-.06l-.3-7.5zm4.34.06a.75.75 0 10-1.5-.06l-.3 7.5a.75.75 0 101.5.06l.3-7.5z"
                            clipRule="evenodd"
                          />
                        </svg>
                      </button>
                    )}
                  </div>
                </td>
              </tr>
              {(expandedActivitiesId === tag.id || (editingId === tag.id && !editingActivitiesClosed)) && (
                <TagActivitiesPanel tag={tag} onClose={() => onCloseActivities(tag.id)} />
              )}
            </Fragment>
          ))}
        </tbody>
      </table>
    </div>
  ) : (
    <div className="text-center py-16 text-neutral-400">{t('tagsPage.empty')}</div>
  )
}
