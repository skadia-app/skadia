import { Fragment, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Link, useNavigate } from 'react-router-dom'
import type { Activity } from '@/api/types'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { SportIcon } from '@/components/SportIcon'
import { displayActivityTitle } from '@/lib/activityTitle'
import { getSourceColor } from '@/lib/comparisonColors'
import { deviceLabel } from '@/lib/deviceUtils'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatDuration } from '@/lib/utils'
import type { ContextMenuState } from './ActivityContextMenu'
import { ActivityRow } from './ActivityRow'

import type { SortColumn } from './useActivitiesListing'
import type { useActivityExpansions } from './useActivityExpansions'
import type { useActivitySelection } from './useActivitySelection'

interface ActivityTableProps {
  activities: Activity[]
  sortBy: SortColumn | null
  sortIndicator: (column: SortColumn) => string
  toggleSort: (column: SortColumn) => void
  selection: ReturnType<typeof useActivitySelection>
  jumpDate: string
  recentlySavedId: string | null
  lastActivityId: string | null
  expansions: ReturnType<typeof useActivityExpansions>
  onVisitActivity: (id: string) => void
  onOpenMenu: (state: ContextMenuState) => void
  onQuickEdit: (activity: Activity) => void
  onConflictClick: (activity: Activity) => void
  /** Stands in place of the rows while there are none. */
  emptyContent?: ReactNode
}

export function ActivityTable({
  activities,
  sortBy,
  sortIndicator,
  toggleSort,
  selection,
  jumpDate,
  recentlySavedId,
  lastActivityId,
  expansions,
  onVisitActivity,
  onOpenMenu,
  onQuickEdit,
  onConflictClick,
  emptyContent,
}: ActivityTableProps) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const { formatDistance, formatElevationGain, formatElevationLoss } = useUnitFormatters()

  const { selectedIds, selectAll, clearSelection, toggleSelect } = selection
  const {
    expandedIds,
    childrenMap,
    childrenErrors,
    toggleExpand,
    expandedGroupIds,
    groupMembersMap,
    toggleGroupExpand,
  } = expansions

  // Sortable column headers.
  const sortableHeaderClass = (column: SortColumn) => {
    const base = 'px-4 py-3 font-medium select-none cursor-pointer transition-colors'
    const active =
      sortBy === column
        ? 'text-neutral-800 dark:text-neutral-200'
        : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-300'
    return `${base} ${active}`
  }

  const allOnPageSelected = activities.length > 0 && activities.every(a => selectedIds.has(a.id))
  const someSelected = selectedIds.size > 0 && !allOnPageSelected

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50">
            {/* Checkbox column */}
            <th className="w-8 pl-3 pr-2 py-3">
              <input
                type="checkbox"
                checked={allOnPageSelected}
                ref={el => {
                  if (el) el.indeterminate = someSelected
                }}
                onChange={() => (allOnPageSelected ? clearSelection() : selectAll(activities))}
                className="w-4 h-4 rounded accent-accent-DEFAULT cursor-pointer"
                aria-label={t('activities.table.selectAll')}
              />
            </th>
            <th className={`text-left ${sortableHeaderClass('started_at')}`} onClick={() => toggleSort('started_at')}>
              {t('activities.table.date')}
              {sortIndicator('started_at')}
            </th>
            <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('activities.table.sport')}
            </th>
            <th className="text-left px-4 py-3 text-neutral-500 dark:text-neutral-400 font-medium">
              {t('activities.table.title')}
            </th>
            <th className={`text-right ${sortableHeaderClass('distance_m')}`} onClick={() => toggleSort('distance_m')}>
              {t('activities.table.distance')}
              {sortIndicator('distance_m')}
            </th>
            <th
              className={`text-right ${sortableHeaderClass('elapsed_time_s')}`}
              onClick={() => toggleSort('elapsed_time_s')}
            >
              {t('activities.table.time')}
              {sortIndicator('elapsed_time_s')}
            </th>
            <th
              className={`text-right ${sortableHeaderClass('elevation_gain_m')}`}
              onClick={() => toggleSort('elevation_gain_m')}
            >
              {t('activities.table.elevation')}
              {sortIndicator('elevation_gain_m')}
            </th>
            {/* Three-dot menu spacer column. */}
            <th className="w-16 pr-2" />
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
          {activities.map((activity, idx) => (
            <Fragment key={activity.id}>
              <ActivityRow
                activity={activity}
                idx={idx}
                highlighted={!!jumpDate && activity.started_at.startsWith(jumpDate)}
                savedHighlight={activity.id === recentlySavedId}
                isLastVisited={activity.id === lastActivityId}
                isSelected={selectedIds.has(activity.id)}
                isMultisport={activity.sport_type === 'multisport'}
                isExpanded={expandedIds.has(activity.id)}
                onExpand={toggleExpand}
                isGroupExpanded={expandedGroupIds.has(activity.id)}
                onGroupExpand={toggleGroupExpand}
                onNavigate={onVisitActivity}
                onContextMenu={(e, id, title, sportType) => {
                  e.preventDefault()
                  const x = Math.min(e.clientX, window.innerWidth - 220)
                  const y = Math.min(e.clientY, window.innerHeight - 80)
                  onOpenMenu({ x, y, activityId: id, activityTitle: title, sportType })
                }}
                onToggleSelect={(id, idx, shiftKey) => toggleSelect(activities, id, idx, shiftKey)}
                onQuickEdit={onQuickEdit}
                onThreeDotClick={(e, id, title, sportType) => {
                  e.stopPropagation()
                  const rect = (e.currentTarget as HTMLElement).getBoundingClientRect()
                  const x = Math.min(rect.left, window.innerWidth - 220)
                  const y = Math.min(rect.bottom + 4, window.innerHeight - 80)
                  onOpenMenu({ x, y, activityId: id, activityTitle: title, sportType })
                }}
                onConflictClick={onConflictClick}
              />
              {activity.recording_group_id &&
                expandedGroupIds.has(activity.id) &&
                (() => {
                  const groupData = groupMembersMap[activity.id]
                  const members = groupData?.members ?? []
                  return (
                    <>
                      {/* Loading state */}
                      {!groupData && (
                        <tr key={`group-loading-${activity.id}`} className="bg-orange-50/40 dark:bg-orange-900/10">
                          <td className="py-1.5 pl-3 pr-2 w-8">
                            <div className="w-4 h-4 border-l-2 border-b-2 border-orange-300 dark:border-orange-700 ml-2" />
                          </td>
                          <td colSpan={7} className="py-1.5 px-4 text-xs text-neutral-400">
                            {t('activities.recordingGroup.loading')}
                          </td>
                        </tr>
                      )}
                      {/* Error state */}
                      {groupData?.error && (
                        <tr key={`group-error-${activity.id}`} className="bg-orange-50/40 dark:bg-orange-900/10">
                          <td className="py-1.5 pl-3 pr-2 w-8">
                            <div className="w-4 h-4 border-l-2 border-b-2 border-orange-300 dark:border-orange-700 ml-2" />
                          </td>
                          <td colSpan={7} className="py-1.5 px-4 text-xs text-red-500">
                            {t('activities.recordingGroup.loadFailed')}
                          </td>
                        </tr>
                      )}
                      {/* Member rows */}
                      {members.map((member, i) => {
                        const isPrimary = member.is_primary || member.activity_id === groupData?.primaryActivityId
                        const formatInfo = [
                          member.original_file_format?.toUpperCase(),
                          member.field_richness != null
                            ? t('activities.recordingGroup.fieldCount', { count: member.field_richness })
                            : null,
                        ]
                          .filter(Boolean)
                          .join(' · ')
                        return (
                          <tr
                            key={member.activity_id}
                            className="bg-orange-50/40 dark:bg-orange-900/10 hover:bg-orange-50/70 dark:hover:bg-orange-900/20 transition-colors cursor-pointer"
                            onClick={() => {
                              navigate(`/activities/${member.activity_id}`)
                            }}
                          >
                            {/* Indent marker */}
                            <td className="py-1.5 pl-3 pr-2 w-8">
                              <div className="w-4 h-4 border-l-2 border-b-2 border-orange-300 dark:border-orange-700 ml-2" />
                            </td>
                            {/* Color dot + Device name + format — spans date+sport+title columns */}
                            <td colSpan={3} className="py-1.5 px-4">
                              <div className="flex items-center gap-2 text-sm">
                                <span
                                  className="w-2.5 h-2.5 rounded-full shrink-0"
                                  style={{ background: getSourceColor(i) }}
                                />
                                <span className="font-medium truncate text-neutral-700 dark:text-neutral-300">
                                  {deviceLabel(member.recording_device_name ?? member.source_device, member.source) ??
                                    t('activities.recordingGroup.unknownDevice')}
                                </span>
                                {formatInfo && (
                                  <span className="text-neutral-400 dark:text-neutral-500 text-xs truncate">
                                    {formatInfo}
                                  </span>
                                )}
                                {isPrimary && (
                                  <span className="shrink-0 px-1.5 py-0.5 rounded text-orange-700 dark:text-orange-300 bg-orange-100 dark:bg-orange-900/30 text-xs font-medium">
                                    {t('activities.recordingGroup.primary')}
                                  </span>
                                )}
                                {member.is_fused && (
                                  <span className="shrink-0 px-1.5 py-0.5 rounded text-purple-700 dark:text-purple-300 bg-purple-100 dark:bg-purple-900/30 text-xs font-medium">
                                    {t('activities.recordingGroup.fused')}
                                  </span>
                                )}
                              </div>
                            </td>
                            {/* Distance */}
                            <td className="py-1.5 px-4 text-right text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
                              {member.distance_m ? formatDistance(member.distance_m) : '—'}
                            </td>
                            {/* Time */}
                            <td className="py-1.5 px-4 text-right text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
                              {member.elapsed_time_s ? formatDuration(member.elapsed_time_s) : '—'}
                            </td>
                            {/* Elevation */}
                            <td className="py-1.5 px-4">
                              {(formatElevationGain(member.elevation_gain_m) ??
                              formatElevationLoss(member.elevation_loss_m)) ? (
                                <div className="flex items-center justify-end gap-1 tabular-nums text-xs">
                                  <span className="inline-block w-[4rem] text-right text-emerald-600 dark:text-emerald-500">
                                    {formatElevationGain(member.elevation_gain_m) ?? ''}
                                  </span>
                                  <span className="text-neutral-300 dark:text-neutral-700 w-3 text-center">
                                    {formatElevationGain(member.elevation_gain_m) &&
                                    formatElevationLoss(member.elevation_loss_m)
                                      ? '/'
                                      : ''}
                                  </span>
                                  <span className="inline-block w-[4rem] text-right text-rose-500 dark:text-rose-400">
                                    {formatElevationLoss(member.elevation_loss_m) ?? ''}
                                  </span>
                                </div>
                              ) : (
                                <div className="text-right text-neutral-400 dark:text-neutral-600 text-xs">—</div>
                              )}
                            </td>
                            {/* 3-dot placeholder */}
                            <td className="w-8" />
                          </tr>
                        )
                      })}
                      {/* Group view link row */}
                      <tr key={`group-link-${activity.id}`} className="bg-orange-50/20 dark:bg-orange-900/5">
                        <td className="py-1 pl-3 pr-2 w-8">
                          <div className="w-4 h-4 border-l-2 border-orange-200 dark:border-orange-800 ml-2" />
                        </td>
                        <td colSpan={7} className="py-1 px-4">
                          <Link
                            to={`/activities/group/${activity.recording_group_id}`}
                            className="text-orange-600 dark:text-orange-400 text-xs hover:underline inline-flex items-center gap-1"
                            onClick={e => e.stopPropagation()}
                          >
                            {t('activities.recordingGroup.openGroupView')}
                          </Link>
                        </td>
                      </tr>
                    </>
                  )
                })()}
              {activity.sport_type === 'multisport' && expandedIds.has(activity.id) && childrenErrors[activity.id] && (
                <tr>
                  <td colSpan={8} className="py-2 px-4">
                    <ActivityPartLoadError part="children" />
                  </td>
                </tr>
              )}
              {activity.sport_type === 'multisport' &&
                expandedIds.has(activity.id) &&
                (childrenMap[activity.id] ?? []).map(child => (
                  <tr
                    key={child.id}
                    className="bg-neutral-50/80 dark:bg-neutral-800/30 cursor-pointer hover:bg-neutral-100 dark:hover:bg-neutral-800/50 transition-colors"
                    onClick={() => {
                      onVisitActivity(child.id)
                      navigate(`/activities/${child.id}`)
                    }}
                  >
                    {/* Indent marker */}
                    <td className="py-1.5 pl-3 pr-2 w-8">
                      <div className="w-4 h-4 border-l-2 border-b-2 border-neutral-300 dark:border-neutral-600 ml-2" />
                    </td>
                    {/* Title + sport + date */}
                    <td colSpan={3} className="py-1.5 px-4">
                      <div className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300">
                        <SportIcon
                          sport={child.sport_type}
                          subType={child.sub_type}
                          isElectric={child.is_electric}
                          className="w-4 h-4 shrink-0 text-neutral-400"
                        />
                        <span className="font-medium truncate">
                          {displayActivityTitle(child, sportLabel(child.sport_type, child.sub_type))}
                        </span>
                      </div>
                    </td>
                    {/* Distance */}
                    <td className="py-1.5 px-4 text-right text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
                      {formatDistance(child.distance_m)}
                    </td>
                    {/* Time */}
                    <td className="py-1.5 px-4 text-right text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
                      {formatDuration(child.elapsed_time_s ?? 0)}
                    </td>
                    {/* Elevation gain/loss */}
                    <td className="py-1.5 px-4">
                      {(formatElevationGain(child.elevation_gain_m) ?? formatElevationLoss(child.elevation_loss_m)) ? (
                        <div className="flex items-center justify-end gap-1 tabular-nums text-xs">
                          <span className="inline-block w-[4rem] text-right text-emerald-600 dark:text-emerald-500">
                            {formatElevationGain(child.elevation_gain_m) ?? ''}
                          </span>
                          <span className="text-neutral-300 dark:text-neutral-700 w-3 text-center">
                            {formatElevationGain(child.elevation_gain_m) && formatElevationLoss(child.elevation_loss_m)
                              ? '/'
                              : ''}
                          </span>
                          <span className="inline-block w-[4rem] text-right text-rose-500 dark:text-rose-400">
                            {formatElevationLoss(child.elevation_loss_m) ?? ''}
                          </span>
                        </div>
                      ) : (
                        <div className="text-right text-neutral-400 dark:text-neutral-600 text-xs">—</div>
                      )}
                    </td>
                    {/* Three-dot placeholder */}
                    <td className="w-8" />
                  </tr>
                ))}
            </Fragment>
          ))}
        </tbody>
      </table>
      {/* Outside the table, which can be wider than a phone screen. */}
      {activities.length === 0 && emptyContent && <div className="px-4 py-12">{emptyContent}</div>}
    </div>
  )
}
