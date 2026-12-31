import { type ReactNode, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { MapPin } from 'lucide-react'
import { fmtDateMedium, fmtDuration } from '@/lib/format'
import { fetchGlobalTopSegmentPRs } from '@/api/segments'
import type { SegmentEffort } from '@/api/segments'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { activityEffortDirectionLabel } from '@/lib/segmentDirection'
import { countsInRanking } from '@/lib/segmentEffortPlaces'
import { effortCourseLabel } from '@/lib/segmentLeaderboard'
import { sportLabel } from '@/lib/sportTaxonomy'
import { cn } from '@/lib/utils'

const RANK_STYLES: Record<number, { bg: string; text: string }> = {
  1: { bg: 'bg-yellow-500/20 dark:bg-yellow-500/20', text: 'text-yellow-600 dark:text-yellow-400' },
  2: { bg: 'bg-neutral-200 dark:bg-neutral-700', text: 'text-neutral-500 dark:text-neutral-400' },
  3: { bg: 'bg-orange-100 dark:bg-orange-500/15', text: 'text-orange-600 dark:text-orange-400' },
}

const DEFAULT_RANK_STYLE = { bg: 'bg-neutral-100 dark:bg-neutral-800', text: 'text-neutral-400 dark:text-neutral-500' }

function rankStyle(rank: number | undefined) {
  if (rank == null) return DEFAULT_RANK_STYLE
  return RANK_STYLES[rank] ?? DEFAULT_RANK_STYLE
}

interface SegmentSectionProps {
  /** The fastest own times of every ranking. The section is shown as soon as there is one. */
  personalPRs: SegmentEffort[]
  /** Predicate to filter by best-efforts sport_group; accepts (sport_type, sub_type) so
   * (running, trail) can be routed to running_trail without false positives. It chooses
   * rows and never changes a place. */
  effortFilter?: (effort: SegmentEffort) => boolean
}

export function SegmentSection({ personalPRs, effortFilter }: SegmentSectionProps) {
  const { t } = useTranslation()
  const [tab, setTab] = useState<'personal' | 'global'>('personal')

  if (personalPRs.length === 0) return null

  // An older server returns stored ranks and no number of people per ranking.
  // Its places are not shown, and it is not asked for them.
  const computed = tab === 'global' && personalPRs.every(countsInRanking)
  const personal = tab === 'personal' && effortFilter ? personalPRs.filter(effortFilter) : personalPRs

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-hidden">
      <div className="px-5 py-3 bg-neutral-50 dark:bg-neutral-800/60 border-b border-neutral-200 dark:border-neutral-800 flex flex-wrap items-center gap-3">
        <MapPin className="w-4 h-4 text-neutral-500" />
        <span className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('records.segments.title')}
        </span>
        <div className="flex gap-1 sm:ml-3">
          <TabButton active={tab === 'personal'} onClick={() => setTab('personal')}>
            {t('records.segments.personal')}
          </TabButton>
          <TabButton active={tab === 'global'} onClick={() => setTab('global')}>
            {t('records.segments.globalTop10')}
          </TabButton>
        </div>
      </div>
      <div className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
        {tab === 'personal' && personal.length === 0 && <Message>{t('records.segments.emptyFilter')}</Message>}
        {tab === 'personal' &&
          personal.map(effort => (
            <EffortRow
              key={effort.id}
              effort={effort}
              rank={countsInRanking(effort) ? effort.personal_rank : undefined}
              detail={fmtDateMedium(effort.started_at)}
            />
          ))}
        {tab === 'global' &&
          (computed ? (
            <TopPlaces effortFilter={effortFilter} />
          ) : (
            <Message>{t('records.segments.comparisonUnavailable')}</Message>
          ))}
      </div>
    </div>
  )
}

/** The places among everyone. They load when the tab is opened. */
function TopPlaces({ effortFilter }: Pick<SegmentSectionProps, 'effortFilter'>) {
  const { t } = useTranslation()
  const { data, isPending, isError, isFetching, refetch } = useQuery({
    queryKey: ['segment-prs-global-top'],
    queryFn: fetchGlobalTopSegmentPRs,
    staleTime: 5 * 60 * 1000,
  })

  if (isPending || (isError && isFetching)) {
    return (
      <div role="status" aria-label={t('records.segments.globalLoading')} className="flex justify-center px-4 py-6">
        <Spinner className="text-neutral-400" />
      </div>
    )
  }
  if (isError) {
    return (
      <div role="alert" className="px-4 py-6 text-center text-sm text-neutral-600 dark:text-neutral-400">
        <p>{t('records.segments.globalFailed')}</p>
        <button
          type="button"
          onClick={() => refetch()}
          className="mt-2 cursor-pointer text-accent-DEFAULT hover:underline"
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }
  const efforts = data.efforts ?? []
  if (efforts.some(effort => effort.participant_count == null)) {
    return <Message>{t('records.segments.comparisonUnavailable')}</Message>
  }
  if (efforts.length === 0) return <Message>{t('records.segments.emptyGlobal')}</Message>
  const rows = effortFilter ? efforts.filter(effortFilter) : efforts
  if (rows.length === 0) return <Message>{t('records.segments.emptyFilter')}</Message>
  return rows.map(effort => (
    <EffortRow
      key={effort.id}
      effort={effort}
      rank={effort.rank_overall}
      detail={t('segmentsList.leaderboard.placeOfPeople', {
        place: effort.rank_overall,
        count: effort.participant_count,
      })}
      record={effort.rank_overall === 1}
    />
  ))
}

function TabButton({ active, onClick, children }: { active: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={onClick}
      className={cn(
        'px-3 py-1 rounded-md text-xs font-medium border',
        active
          ? 'bg-orange-500/15 text-orange-500 dark:text-orange-400 border-orange-500/25'
          : 'text-neutral-500 border-neutral-300 dark:border-neutral-700 hover:text-neutral-700 dark:hover:text-neutral-300',
      )}
    >
      {children}
    </button>
  )
}

function Message({ children }: { children: ReactNode }) {
  return <div className="px-4 py-6 text-center text-sm text-neutral-500">{children}</div>
}

/** A time with the ranking it belongs to: sport, direction and, unless it is the course of today, the course. */
function EffortRow({
  effort,
  rank,
  detail,
  record,
}: {
  effort: SegmentEffort
  rank: number | undefined
  detail: string
  record?: boolean
}) {
  const { t, i18n } = useTranslation()
  const style = rankStyle(rank)
  const ranking = [
    sportLabel(effort.leaderboard_sport_type || effort.sport_type, undefined, {
      language: supportedLanguageFrom(i18n.language),
    }),
    activityEffortDirectionLabel(effort, t),
    effortCourseLabel(effort.course, t),
  ].filter(Boolean)
  return (
    <Link
      to={`/activities/${effort.activity_id}`}
      className="px-4 py-2.5 flex items-center gap-3 hover:bg-neutral-50 dark:hover:bg-neutral-800/30 transition-colors"
    >
      <span
        className={cn(
          'w-6 h-6 shrink-0 rounded-full text-[10px] font-bold flex items-center justify-center',
          style.bg,
          style.text,
        )}
      >
        {rank ? `#${rank}` : '—'}
      </span>
      <div className="flex-1 min-w-0">
        <div className="text-sm font-medium text-neutral-800 dark:text-neutral-200 truncate">
          {effort.segment_name ?? t('records.segments.unknown')}
        </div>
        <div className="text-xs text-neutral-500">{detail}</div>
        <div className="text-xs text-neutral-500">{ranking.join(' · ')}</div>
      </div>
      <span className="text-sm font-bold tabular-nums">{fmtDuration(effort.elapsed_time_s)}</span>
      {record && (
        <span className="px-2 py-0.5 rounded text-[10px] font-bold bg-yellow-500/15 text-yellow-600 dark:text-yellow-400 border border-yellow-500/20">
          {t('records.segments.record')}
        </span>
      )}
    </Link>
  )
}
