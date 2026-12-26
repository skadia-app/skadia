import type { MouseEvent as ReactMouseEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import { MoreVertical, Pencil } from 'lucide-react'
import type { Activity } from '@/api/types'
import { SportIcon } from '@/components/SportIcon'
import SportConflictBadge from '@/components/SportConflictBadge'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtActivityDateShort, fmtTime } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatDuration } from '@/lib/utils'

interface ActivityRowProps {
  activity: Activity
  idx: number
  highlighted?: boolean
  savedHighlight?: boolean
  isLastVisited?: boolean
  isSelected: boolean
  isMultisport?: boolean
  isExpanded?: boolean
  onExpand?: (id: string) => void
  isGroupExpanded?: boolean
  onGroupExpand?: (activityId: string, groupId: string) => void
  onNavigate: (id: string) => void
  onContextMenu: (e: ReactMouseEvent, id: string, title: string | null | undefined, sportType: string) => void
  onToggleSelect: (id: string, idx: number, shiftKey: boolean) => void
  onQuickEdit: (activity: Activity) => void
  onThreeDotClick: (
    e: ReactMouseEvent<HTMLButtonElement>,
    id: string,
    title: string | null | undefined,
    sportType: string,
  ) => void
  onConflictClick?: (activity: Activity) => void
}

export function ActivityRow({
  activity,
  idx,
  highlighted,
  savedHighlight,
  isLastVisited,
  isSelected,
  isMultisport,
  isExpanded,
  onExpand,
  isGroupExpanded,
  onGroupExpand,
  onNavigate,
  onContextMenu,
  onToggleSelect,
  onQuickEdit,
  onThreeDotClick,
  onConflictClick,
}: ActivityRowProps) {
  const { t } = useTranslation()
  const { formatDistance, formatElevationGain, formatElevationLoss } = useUnitFormatters()
  const navigate = useNavigate()
  const label = sportLabel(activity.sport_type, activity.sub_type)
  const title = displayActivityTitle(activity, '')
  const menuTitle = displayActivityTitle(activity, activity.id)
  const date = new Date(activity.started_at)
  const gain = formatElevationGain(activity.elevation_gain_m)
  const loss = formatElevationLoss(activity.elevation_loss_m)

  function handleClick() {
    onNavigate(activity.id)
    navigate(`/activities/${activity.id}`)
  }

  let rowClass =
    'even:bg-neutral-50/50 dark:even:bg-neutral-800/20 hover:bg-neutral-100 dark:hover:bg-neutral-900/60 transition-colors cursor-pointer group'
  if (isSelected) {
    rowClass =
      'bg-orange-50/70 dark:bg-orange-900/15 hover:bg-accent-100/60 dark:hover:bg-orange-900/25 transition-colors cursor-pointer group'
  } else if (savedHighlight) {
    rowClass =
      'bg-emerald-50 dark:bg-emerald-900/20 even:bg-emerald-50 dark:even:bg-emerald-900/20 animate-activity-quick-edit-saved transition-colors cursor-pointer group'
  } else if (isLastVisited) {
    rowClass =
      'bg-accent-100/60 dark:bg-orange-900/25 ring-1 ring-inset ring-orange-400/40 dark:ring-accent-DEFAULT/30 hover:bg-accent-100/80 dark:hover:bg-orange-900/35 transition-colors cursor-pointer group'
  } else if (highlighted) {
    rowClass =
      'bg-orange-50 dark:bg-orange-900/20 even:bg-orange-50 dark:even:bg-orange-900/20 hover:bg-neutral-100 dark:hover:bg-neutral-900/60 transition-colors cursor-pointer group'
  }

  const titleClass =
    isLastVisited && !isSelected
      ? 'text-accent-600 dark:text-orange-400 font-medium'
      : 'text-neutral-800 dark:text-neutral-200 font-medium group-hover:text-accent-DEFAULT dark:group-hover:text-orange-400 transition-colors'

  const rowBadge = activity.is_indoor
    ? { letter: 'I', className: 'text-blue-500', label: t('workshopOperations.activityModifiers.indoor') }
    : activity.is_electric
      ? { letter: 'E', className: 'text-green-600', label: t('workshopOperations.activityModifiers.electric') }
      : activity.is_virtual
        ? { letter: 'V', className: 'text-purple-500', label: t('workshopOperations.activityModifiers.virtual') }
        : activity.sport_type === 'multisport'
          ? { letter: 'M', className: 'text-red-800', label: t('activities.groupModal.defaultTitle') }
          : (activity.fusion_memberships?.length ?? 0) > 0
            ? { letter: 'F', className: 'text-violet-600', label: t('activities.row.fusionResult') }
            : activity.recording_group_id
              ? { letter: 'G', className: 'text-orange-600', label: t('activities.row.recordingGroup') }
              : null

  return (
    <tr
      onClick={handleClick}
      onContextMenu={e => onContextMenu(e, activity.id, menuTitle, activity.sport_type)}
      className={rowClass}
    >
      {/* Checkbox */}
      <td className="py-3 pl-3 pr-2 w-8" onClick={e => e.stopPropagation()}>
        <input
          type="checkbox"
          checked={isSelected}
          onChange={e => onToggleSelect(activity.id, idx, (e.nativeEvent as MouseEvent).shiftKey ?? false)}
          className="w-4 h-4 rounded accent-accent-DEFAULT cursor-pointer"
          aria-label={t('activities.row.selectActivity', { title: menuTitle })}
        />
      </td>
      <td className="px-4 py-3 text-neutral-500 dark:text-neutral-400">
        {fmtActivityDateShort(activity.started_at, activity.timezone)}
        <span className="ml-2 text-neutral-400 dark:text-neutral-600 text-xs">{fmtTime(date, activity.timezone)}</span>
      </td>
      <td className="px-4 py-3">
        <span className="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400">
          <span className="w-4 text-center text-xs flex-shrink-0">
            {rowBadge && (
              <span
                className={`${rowBadge.className} font-bold text-sm`}
                role="img"
                aria-label={rowBadge.label}
                title={rowBadge.label}
              >
                {rowBadge.letter}
              </span>
            )}
          </span>
          <SportIcon
            sport={activity.sport_type}
            subType={activity.sub_type}
            isElectric={activity.is_electric}
            className="w-4 h-4 flex-shrink-0"
          />
          <span className="text-xs">{label}</span>
          {activity.sport_conflict_pending && onConflictClick && (
            <span onClick={e => e.stopPropagation()}>
              <SportConflictBadge onClick={() => onConflictClick(activity)} />
            </span>
          )}
        </span>
      </td>
      <td className={`px-4 py-3 ${titleClass}`}>
        <div className="flex items-center gap-1.5">
          {isMultisport && (
            <button
              onClick={e => {
                e.stopPropagation()
                onExpand?.(activity.id)
              }}
              className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer transition-colors shrink-0"
              aria-expanded={!!isExpanded}
              title={t('activities.row.showDisciplines')}
            >
              <svg
                className={`w-3 h-3 transition-transform ${isExpanded ? 'rotate-90' : ''}`}
                fill="currentColor"
                viewBox="0 0 20 20"
              >
                <path
                  fillRule="evenodd"
                  d="M7.293 14.707a1 1 0 010-1.414L10.586 10 7.293 6.707a1 1 0 011.414-1.414l4 4a1 1 0 010 1.414l-4 4a1 1 0 01-1.414 0z"
                  clipRule="evenodd"
                />
              </svg>
            </button>
          )}
          {activity.recording_group_id && (
            <button
              onClick={e => {
                e.stopPropagation()
                onGroupExpand?.(activity.id, activity.recording_group_id!)
              }}
              className="text-orange-400 hover:text-orange-600 dark:hover:text-orange-300 cursor-pointer transition-colors shrink-0"
              title={t('activities.row.showRecordingGroup')}
            >
              <svg
                className={`w-3 h-3 transition-transform ${isGroupExpanded ? 'rotate-90' : ''}`}
                fill="currentColor"
                viewBox="0 0 20 20"
              >
                <path
                  fillRule="evenodd"
                  d="M7.293 14.707a1 1 0 010-1.414L10.586 10 7.293 6.707a1 1 0 011.414-1.414l4 4a1 1 0 010 1.414l-4 4a1 1 0 01-1.414 0z"
                  clipRule="evenodd"
                />
              </svg>
            </button>
          )}
          <span>
            {title || <span className="text-neutral-400 font-normal italic">{t('activities.row.noTitle')}</span>}
          </span>
        </div>
      </td>
      <td className="px-4 py-3 text-right text-neutral-700 dark:text-neutral-300 tabular-nums">
        {formatDistance(activity.distance_m)}
      </td>
      <td className="px-4 py-3 text-right text-neutral-700 dark:text-neutral-300 tabular-nums">
        {formatDuration(activity.elapsed_time_s ?? 0)}
      </td>
      {/* Elevation gain/loss */}
      <td className="px-4 py-3">
        {(gain ?? loss) ? (
          <div className="flex items-center justify-end gap-1 tabular-nums text-sm">
            <span className="inline-block w-[4.5rem] text-right text-emerald-600 dark:text-emerald-500">
              {gain ?? ''}
            </span>
            <span className="text-neutral-300 dark:text-neutral-700 w-3 text-center">{gain && loss ? '/' : ''}</span>
            <span className="inline-block w-[4.5rem] text-right text-rose-500 dark:text-rose-400">{loss ?? ''}</span>
          </div>
        ) : (
          <div className="text-right text-neutral-400 dark:text-neutral-600">—</div>
        )}
      </td>
      {/* Three-dot menu */}
      <td className="py-3 pl-0 pr-2 w-16" onClick={e => e.stopPropagation()}>
        <button
          onClick={() => onQuickEdit(activity)}
          className="rounded p-1 text-neutral-400 opacity-0 transition-opacity hover:bg-neutral-100 hover:text-neutral-600 focus:opacity-100 group-hover:opacity-100 dark:hover:bg-neutral-800 dark:hover:text-neutral-300"
          aria-label={t('activities.row.quickEditAria')}
          title={t('activities.contextMenu.quickEdit')}
        >
          <Pencil className="h-4 w-4" />
        </button>
        <button
          onClick={e => onThreeDotClick(e, activity.id, menuTitle, activity.sport_type)}
          className="p-1 rounded hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer opacity-0 group-hover:opacity-100 transition-opacity"
          aria-label={t('activities.row.activityMenu')}
        >
          <MoreVertical className="h-4 w-4" />
        </button>
      </td>
    </tr>
  )
}
