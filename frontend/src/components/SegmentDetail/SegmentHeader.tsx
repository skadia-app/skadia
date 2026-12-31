import type { ReactNode } from 'react'
import { ArrowLeft, Lock } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { Segment } from '@/api/segments'
import DifficultyBadge from '@/components/DifficultyBadge'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { SegmentActionMenus, type SegmentViewer } from './SegmentActionMenus'
import { ZoneHiddenNotice } from './ZoneHiddenNotice'

const SPORT_GROUPS = ['bike', 'foot', 'swim', 'ski', 'paddle', 'generic']
const SEGMENT_TYPES = ['standard', 'trail', 'lap', 'lift', 'wintersport', 'wassersport']
const CLIMB_TYPES = ['standard', 'bergauf', 'bergab']

const known = (values: string[], value: string) => (values.includes(value) ? value : 'unknown')

export interface SegmentHeaderProps {
  segment: Segment
  viewer?: SegmentViewer | null
  onEdit: (focus: 'all' | 'visibility') => void
  onEditCourse: () => void
  /** The own figures, shown at the end. */
  standing?: ReactNode
}

export function SegmentHeader({ segment, viewer, onEdit, onEditCourse, standing }: SegmentHeaderProps) {
  const { t } = useTranslation()
  return (
    <header className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Link
          to="/segments"
          className="flex items-center gap-2 text-sm text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300"
        >
          <ArrowLeft size={16} aria-hidden="true" /> {t('navigation.segments')}
        </Link>
        <div className="ml-auto">
          <SegmentActionMenus
            segment={segment}
            viewer={viewer}
            onEditDetails={() => onEdit('all')}
            onEditCourse={onEditCourse}
          />
        </div>
      </div>
      <div className="flex min-w-0 flex-col gap-3 [overflow-wrap:anywhere]">
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{segment.name}</h1>
        <Facts segment={segment} />
        <Notes segment={segment} />
        {segment.zone_hidden_at && (
          <ZoneHiddenNotice segmentId={segment.id} state={segment.state} onShare={() => onEdit('visibility')} />
        )}
        {segment.description && <p className="text-sm text-neutral-600 dark:text-neutral-400">{segment.description}</p>}
        {standing}
      </div>
    </header>
  )
}

const chipClass = 'px-2 py-0.5 rounded-full bg-neutral-100 dark:bg-neutral-800'

function Facts({ segment }: { segment: Segment }) {
  const { t } = useTranslation()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const isCheckpointCourse = segment.course_kind === 'checkpoint_sequence'
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-sm text-neutral-500 dark:text-neutral-400">
      <span className={chipClass}>{t(`segmentDetail.sportGroups.${known(SPORT_GROUPS, segment.sport_group)}`)}</span>
      {isCheckpointCourse && <span className={chipClass}>{t('segmentDetail.metadata.checkpointCourse')}</span>}
      {!isCheckpointCourse && segment.segment_type !== 'standard' && (
        <span className={chipClass}>{t(`segmentDetail.types.${known(SEGMENT_TYPES, segment.segment_type)}`)}</span>
      )}
      {segment.distance_m != null && <span>{formatDistance(segment.distance_m)}</span>}
      {segment.elevation_gain_m != null && segment.elevation_gain_m > 0 && (
        <span>+{formatElevation(segment.elevation_gain_m)}</span>
      )}
      {segment.segment_type !== 'lift' && segment.climb_type && segment.climb_type !== 'standard' && (
        <span>{t(`segmentDetail.climbTypes.${known(CLIMB_TYPES, segment.climb_type)}`)}</span>
      )}
      {/* Times include own private ones, people only those with public times: never "x of y". */}
      <span>{t('segmentDetail.header.times', { count: segment.effort_count })}</span>
      {segment.athlete_count > 0 && (
        <span>{t('segmentsList.leaderboard.people', { count: segment.athlete_count })}</span>
      )}
    </div>
  )
}

function Notes({ segment }: { segment: Segment }) {
  const { t } = useTranslation()
  const isCheckpointCourse = segment.course_kind === 'checkpoint_sequence'
  const meta = segment.segment_type_meta
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs text-neutral-500 empty:hidden dark:text-neutral-400">
      {!isCheckpointCourse && ['trail', 'wintersport'].includes(segment.segment_type) && (
        <DifficultyBadge
          sac={meta?.sac_scale as string}
          mtb={meta?.mtb_scale as string}
          color={meta?.difficulty_color as string}
        />
      )}
      {segment.visibility === 'private' && (
        <span className="flex items-center gap-1">
          <Lock className="h-3 w-3" aria-hidden="true" />
          {t('segmentDetail.metadata.private')}
        </span>
      )}
      <OverlayNotes summary={segment.overlay_summary} />
      {isCheckpointCourse && <Checkpoints segment={segment} />}
    </div>
  )
}

function OverlayNotes({ summary }: { summary: Segment['overlay_summary'] }) {
  const { t } = useTranslation()
  if (!summary) return null
  const { public_open_report_count: reports, public_comment_count: comments, current_condition_state: state } = summary
  return (
    <>
      {reports > 0 && <span className={chipClass}>{t('segmentDetail.overlay.openReports', { count: reports })}</span>}
      {state && <span className={chipClass}>{t('segmentDetail.overlay.condition', { state })}</span>}
      {comments > 0 && <span className={chipClass}>{t('segmentDetail.overlay.comments', { count: comments })}</span>}
    </>
  )
}

function Checkpoints({ segment }: { segment: Segment }) {
  const { t } = useTranslation()
  if (!segment.control_summary) return null
  const labels = segment.controls?.map((control, index) =>
    control.role === 'start' || control.role === 'finish'
      ? t(`segmentDetail.controls.${control.role}`)
      : String(index + 1),
  )
  return (
    <>
      <span className={chipClass}>
        {t('segmentDetail.controls.checkpoints', { count: segment.control_summary.control_count })}
      </span>
      {!!labels?.length && <span className={chipClass}>{labels.join(' -> ')}</span>}
    </>
  )
}
