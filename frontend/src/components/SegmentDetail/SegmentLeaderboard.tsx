import { useId, useState } from 'react'
import { useQuery, type UseQueryResult } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchSegmentLeaderboard, NO_SUB_TYPE, type Segment, type SegmentVersions } from '@/api/segments'
import DateRangePicker from '@/components/DateRangePicker'
import { Pill } from '@/components/ui/Pill'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { segmentDirectionLabel, segmentHasDirection } from '@/lib/segmentDirection'
import {
  ALL_VERSIONS,
  hasLeaderboardFilters,
  leaderboardPeriodLabel,
  NO_LEADERBOARD_FILTERS,
  resolveLeaderboard,
  type ElectricChoice,
  type LeaderboardChoice,
} from '@/lib/segmentLeaderboard'
import { sportLabel } from '@/lib/sportTaxonomy'
import { LeaderboardTable } from './LeaderboardTable'
import { SegmentLoadError } from './SegmentLoadError'

interface SegmentLeaderboardProps {
  segment: Segment
  viewerId?: string
  /** The request for the versions and what there are public times for. */
  versions: Pick<UseQueryResult<SegmentVersions>, 'data' | 'isError' | 'isLoading' | 'isFetching' | 'refetch'>
  /** Opens the own times of a sport, where some do not count for everyone. */
  onShowOwnTimes: (sport: string, direction?: 'forward' | 'reverse') => void
}

/** The best time of every person, with its own choice of sport, course, direction and filters. */
export function SegmentLeaderboard({ segment, viewerId, versions, onShowOwnTimes }: SegmentLeaderboardProps) {
  const { t } = useTranslation()
  // An older server does not say what there are times for.
  const data = Array.isArray(versions.data?.sports) ? versions.data : undefined
  const failed = versions.isError || (!!versions.data && !data)
  return (
    <div className="space-y-3 text-sm [overflow-wrap:anywhere]">
      {failed && (
        <SegmentLoadError
          message={t('segmentsList.leaderboard.failed')}
          onRetry={versions.refetch}
          busy={versions.isFetching}
        />
      )}
      {versions.isLoading && <Loading />}
      {data && (
        <Leaderboard
          key={`${segment.id}/${viewerId}`}
          segment={segment}
          viewerId={viewerId}
          data={data}
          failed={failed}
          onShowOwnTimes={onShowOwnTimes}
        />
      )}
    </div>
  )
}

function Loading() {
  const { t } = useTranslation()
  return (
    <p role="status" className="flex items-center justify-center gap-2 py-6">
      <Spinner />
      {t('segmentsList.leaderboard.loading')}
    </p>
  )
}

type Board = NonNullable<ReturnType<typeof resolveLeaderboard>>
type Change = (next: Partial<LeaderboardChoice>) => void

function useBoard(data: SegmentVersions) {
  const [state, setState] = useState(() => ({ data, board: resolveLeaderboard(data, {}) }))
  let { board } = state
  if (state.data !== data) {
    // Drop vanished choices for good, but keep a deliberately empty period open.
    board = resolveLeaderboard(data, board?.selection ?? {}, !!board?.query)
    setState({ data, board })
  }
  const change: Change = patch => setState({ data, board: resolveLeaderboard(data, { ...board?.selection, ...patch }) })
  return [board, change] as const
}

function Leaderboard({
  segment,
  viewerId,
  data,
  failed,
  onShowOwnTimes,
}: Omit<SegmentLeaderboardProps, 'versions'> & { data: SegmentVersions; failed: boolean }) {
  const { t } = useTranslation()
  const [board, change] = useBoard(data)
  const query = board?.query
  const entries = useQuery({
    queryKey: ['segment-leaderboard', segment.id, viewerId, query],
    queryFn: () => fetchSegmentLeaderboard(segment.id, query),
    enabled: !!query,
  })
  if (!board) return failed ? null : <p>{t('segmentsList.leaderboard.empty')}</p>
  const rows = entries.data
  // Offer and list are separate answers and can come from different servers. A
  // list without the number of people comes from one that does not know all filters.
  const outdated = !!rows?.length && rows[0].participant_count === undefined
  const filtered = hasLeaderboardFilters(board.selection)
  const filterable = !!board.filters && !outdated
  // Its fields disappear, so none of them may stay in effect unseen.
  if (outdated && filtered) change(NO_LEADERBOARD_FILTERS)
  const settled = !failed && !entries.isError && !entries.isLoading
  return (
    <>
      <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
        <CourseChoice segment={segment} data={data} board={board} change={change} />
        {filterable && (query || filtered) && <Filters board={board} change={change} />}
      </div>
      {board.selection.period === ALL_VERSIONS && (
        <p className="text-neutral-600 dark:text-neutral-300">{t('segmentsList.leaderboard.caution')}</p>
      )}
      {entries.isError && (
        <SegmentLoadError
          message={t('segmentsList.leaderboard.failed')}
          onRetry={entries.refetch}
          busy={entries.isFetching}
        />
      )}
      {entries.isLoading && <Loading />}
      {!!rows?.length && (
        <>
          {filterable && (
            <p className="text-neutral-600 dark:text-neutral-300">
              {t('segmentsList.leaderboard.people', { count: rows[0].participant_count })}
            </p>
          )}
          <LeaderboardTable entries={rows} viewerId={viewerId} />
        </>
      )}
      {!rows?.length && settled && (
        <NoRows board={board} change={change} onShowOwnTimes={viewerId ? onShowOwnTimes : undefined} />
      )}
    </>
  )
}

const selectClass =
  'block mt-1 w-full min-w-0 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 px-2 py-1.5 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

function CourseChoice({
  segment,
  data,
  board,
  change,
}: {
  segment: Segment
  data: SegmentVersions
  board: Board
  change: Change
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { periods, selection, directions } = board
  return (
    <>
      {data.sports.length === 1 ? (
        <div>
          {t('segmentDetail.performanceFilters.sport')}
          <p className="mt-1 py-1.5 font-medium">{sportLabel(data.sports[0].sport_type, undefined, { language })}</p>
        </div>
      ) : (
        <label className="min-w-0">
          {t('segmentDetail.performanceFilters.sport')}
          <select
            className={selectClass}
            value={selection.sport}
            onChange={event => change({ sport: event.target.value, direction: undefined })}
          >
            {data.sports.map(({ sport_type }) => (
              <option key={sport_type} value={sport_type}>
                {sportLabel(sport_type, undefined, { language })}
              </option>
            ))}
          </select>
        </label>
      )}
      {periods.length > 1 && (
        <label className="min-w-0">
          {t('segmentsList.leaderboard.period')}
          <select
            className={selectClass}
            value={selection.period}
            onChange={event => change({ period: event.target.value })}
          >
            {periods.map(p => (
              <option key={p.id} value={p.id}>
                {leaderboardPeriodLabel(p, t)}
              </option>
            ))}
          </select>
        </label>
      )}
      {segmentHasDirection(segment) && directions.size > 1 && (
        <label className="min-w-0">
          {t('segmentDetail.performanceFilters.direction')}
          <select
            className={selectClass}
            value={selection.direction}
            onChange={event => change({ direction: event.target.value === 'reverse' ? 'reverse' : 'forward' })}
          >
            <option value="forward">{segmentDirectionLabel(segment, false, t)}</option>
            <option value="reverse">{segmentDirectionLabel(segment, true, t)}</option>
          </select>
        </label>
      )}
    </>
  )
}

function Filters({ board, change }: { board: Board; change: Change }) {
  const { t, i18n } = useTranslation()
  const labelId = useId()
  const language = supportedLanguageFrom(i18n.language)
  const { selection, filters } = board
  return (
    <>
      {!!filters?.subTypes.length && (
        <label className="min-w-0">
          {t('segmentsList.leaderboard.subType')}
          <select
            className={selectClass}
            value={selection.subType ?? ''}
            onChange={event => change({ subType: event.target.value })}
          >
            <option value="">{t('common.all')}</option>
            {filters.subTypes.map(id => (
              <option key={id} value={id}>
                {id === NO_SUB_TYPE
                  ? t('segmentsList.leaderboard.noSubType')
                  : sportLabel(selection.sport ?? '', id, { language })}
              </option>
            ))}
          </select>
        </label>
      )}
      {filters?.electric && (
        <label className="min-w-0">
          {t('segmentsList.leaderboard.electric')}
          <select
            className={selectClass}
            value={selection.electric ?? ''}
            onChange={event => change({ electric: (event.target.value || undefined) as ElectricChoice | undefined })}
          >
            <option value="">{t('common.all')}</option>
            <option value="exclude_electric">{t('segmentsList.leaderboard.withoutElectric')}</option>
            <option value="only_electric">{t('segmentsList.leaderboard.onlyElectric')}</option>
          </select>
        </label>
      )}
      <div role="group" aria-labelledby={labelId} className="min-w-0 col-span-full sm:col-auto">
        <span id={labelId} className="block mb-1">
          {t('segmentsList.leaderboard.dateRange')}
        </span>
        <DateRangePicker
          dateFrom={selection.from ?? ''}
          dateTo={selection.to ?? ''}
          onChange={(from, to) => change({ from, to })}
          emptyLabel={t('common.all')}
        />
      </div>
    </>
  )
}

interface NoRowsProps {
  board: Board
  change: Change
  /** Only for signed-in people. */
  onShowOwnTimes?: SegmentLeaderboardProps['onShowOwnTimes']
}

function NoRows(props: NoRowsProps) {
  const { board, change } = props
  const { t } = useTranslation()
  if (!board.query || !hasLeaderboardFilters(board.selection)) {
    return <Empty {...props} />
  }
  return (
    <div className="space-y-2 py-3">
      <p>{t('segmentsList.leaderboard.noMatch')}</p>
      <button
        className="text-accent-DEFAULT hover:underline cursor-pointer"
        onClick={() => change(NO_LEADERBOARD_FILTERS)}
      >
        {t('map.filters.resetFilters')}
      </button>
    </div>
  )
}

function Empty({ board, change, onShowOwnTimes }: NoRowsProps) {
  const { t } = useTranslation()
  const { ownTimes } = board
  const showOwnTimes = onShowOwnTimes && ownTimes && (() => onShowOwnTimes(ownTimes.sport, ownTimes.direction))
  return (
    <div className="space-y-2 py-3">
      <p>
        {showOwnTimes
          ? t('segmentsList.leaderboard.privateOnly')
          : board.alternatives.length
            ? t('segmentsList.leaderboard.emptyPeriod')
            : t('segmentsList.leaderboard.empty')}
      </p>
      <div className="flex flex-wrap gap-2">
        {showOwnTimes && (
          <button className="text-accent-DEFAULT hover:underline cursor-pointer" onClick={showOwnTimes}>
            {t('segmentsList.leaderboard.showMine')}
          </button>
        )}
        {board.alternatives.map(p => (
          <Pill key={p.id} onClick={() => change({ period: p.id })}>
            {leaderboardPeriodLabel(p, t)}
          </Pill>
        ))}
      </div>
    </div>
  )
}
