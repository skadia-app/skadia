import { useId, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchSegmentLeaderboard,
  fetchSegmentVersions,
  type LeaderboardEntry,
  type Segment,
  type SegmentVersions,
} from '@/api/segments'
import { ModalHeader } from '@/components/ui/ModalHeader'
import { ModalShell } from '@/components/ui/ModalShell'
import { Pill } from '@/components/ui/Pill'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateCompact, fmtDuration } from '@/lib/format'
import { segmentDirectionLabel, segmentHasDirection } from '@/lib/segmentDirection'
import {
  ALL_VERSIONS,
  leaderboardPeriodLabel,
  resolveLeaderboard,
  type LeaderboardChoice,
} from '@/lib/segmentLeaderboard'
import { sportLabel } from '@/lib/sportTaxonomy'

interface LeaderboardProps {
  segment: Segment
  viewerId?: string
}

export function LeaderboardModal({
  segment,
  viewerId,
  ownRun,
  onClose,
}: LeaderboardProps & { ownRun: boolean; onClose: () => void }) {
  const { t } = useTranslation()
  const titleId = useId()
  const versions = useQuery({
    queryKey: ['segment-versions', segment.id, viewerId],
    queryFn: async () => {
      const data = await fetchSegmentVersions(segment.id)
      if (!Array.isArray(data.sports)) throw new Error('Missing leaderboard sports')
      return data
    },
  })
  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-3xl"
      ariaLabelledBy={titleId}
      className="w-full min-w-0 mx-3 max-h-[90dvh] flex flex-col gap-3 p-4"
    >
      <ModalHeader titleId={titleId} onClose={onClose}>
        {t('segmentsList.leaderboard.title')}
      </ModalHeader>
      <div className="overflow-y-auto space-y-3 text-sm [overflow-wrap:anywhere]">
        <p className="font-medium">{segment.name}</p>
        {ownRun && <p role="status">{t('segmentDetail.comparison.recalculating')}</p>}
        {versions.isError && <LoadError retry={versions.refetch} />}
        {versions.isLoading && <Loading />}
        {versions.data && (
          <Leaderboard
            key={viewerId}
            segment={segment}
            viewerId={viewerId}
            data={versions.data}
            failed={versions.isError}
          />
        )}
      </div>
    </ModalShell>
  )
}

function LoadError({ retry }: { retry: () => void }) {
  const { t } = useTranslation()
  return (
    <div
      role="alert"
      className="flex items-center justify-between gap-2 rounded-lg border px-3 py-2 bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200"
    >
      {t('segmentsList.leaderboard.failed')}
      <button className="underline cursor-pointer shrink-0" onClick={() => retry()}>
        {t('common.retry')}
      </button>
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

function Leaderboard({
  segment,
  viewerId,
  data,
  failed,
}: LeaderboardProps & { data: SegmentVersions; failed: boolean }) {
  const { t } = useTranslation()
  const [state, setState] = useState(() => ({ data, board: resolveLeaderboard(data, { mine: false }) }))
  let { board } = state
  if (state.data !== data) {
    // Drop vanished choices for good, but keep a deliberately empty period open.
    board = resolveLeaderboard(data, board?.selection ?? { mine: false }, !!board?.query)
    setState({ data, board })
  }
  const query = board?.query
  const entries = useQuery({
    queryKey: ['segment-leaderboard', segment.id, viewerId, query],
    queryFn: () => fetchSegmentLeaderboard(segment.id, query),
    enabled: !!query,
  })
  if (!board) return failed ? null : <p>{t('segmentsList.leaderboard.empty')}</p>
  const change: Change = patch => {
    const choice = { ...board.selection, ...patch }
    setState({
      data,
      board: resolveLeaderboard(data, choice, patch.mine !== undefined && patch.mine !== board.selection.mine),
    })
  }
  return (
    <>
      {viewerId && (
        <div className="flex gap-2">
          {[false, true].map(mine => (
            <Pill
              key={String(mine)}
              active={mine === board.selection.mine}
              ariaPressed={mine === board.selection.mine}
              onClick={() => change({ mine })}
            >
              {mine ? t('segmentsList.leaderboard.onlyMine') : t('common.all')}
            </Pill>
          ))}
        </div>
      )}
      <Filters segment={segment} data={data} board={board} change={change} />
      {board.selection.period === ALL_VERSIONS && (
        <p className="text-neutral-600 dark:text-neutral-300">{t('segmentsList.leaderboard.caution')}</p>
      )}
      {entries.isError && <LoadError retry={entries.refetch} />}
      {entries.isLoading && <Loading />}
      {entries.data?.length ? (
        <Table entries={entries.data} />
      ) : (
        !failed &&
        !entries.isError &&
        !entries.isLoading && <Empty board={board} change={change} signedIn={!!viewerId} />
      )}
    </>
  )
}

const selectClass =
  'block mt-1 w-full min-w-0 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 px-2 py-1.5 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

function Filters({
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
    <div className="grid gap-3 sm:grid-cols-[repeat(auto-fit,minmax(10rem,1fr))]">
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
    </div>
  )
}

function Empty({ board, change, signedIn }: { board: Board; change: Change; signedIn: boolean }) {
  const { t } = useTranslation()
  const offerMine = signedIn && board.privateOnly
  return (
    <div className="space-y-2 py-3">
      <p>
        {offerMine
          ? t('segmentsList.leaderboard.privateOnly')
          : board.alternatives.length
            ? t('segmentsList.leaderboard.emptyPeriod')
            : t('segmentsList.leaderboard.empty')}
      </p>
      <div className="flex flex-wrap gap-2">
        {offerMine && (
          <button className="text-accent-DEFAULT hover:underline cursor-pointer" onClick={() => change({ mine: true })}>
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

function Table({ entries }: { entries: LeaderboardEntry[] }) {
  const { t } = useTranslation()
  return (
    <table className="w-full text-xs sm:text-sm">
      <thead>
        <tr className="border-b border-neutral-200 dark:border-neutral-700 text-left whitespace-nowrap text-neutral-600 dark:text-neutral-400">
          <th className="py-2 pr-3">{t('segmentsList.leaderboard.columns.rank')}</th>
          <th>{t('segmentsList.leaderboard.columns.athlete')}</th>
          <th className="pl-2 text-right">{t('segmentsList.leaderboard.columns.time')}</th>
          <th className="pl-3 sm:pl-6">{t('segmentsList.leaderboard.columns.date')}</th>
          <th className="hidden sm:table-cell pl-6">{t('segmentsList.leaderboard.columns.gear')}</th>
        </tr>
      </thead>
      <tbody>
        {entries.map(entry => (
          <tr
            key={entry.id}
            className="border-b border-neutral-100 dark:border-neutral-800 even:bg-neutral-50/50 dark:even:bg-neutral-800/20"
          >
            <td className="py-2 pr-3 whitespace-nowrap">
              {entry.rank_overall === 1 ? (
                <span className="inline-flex items-center justify-center w-6 h-6 rounded-full bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400 font-bold text-xs">
                  1
                </span>
              ) : entry.rank_overall == null ? (
                '–'
              ) : (
                `#${entry.rank_overall}`
              )}
            </td>
            <td className="w-full sm:w-1/2 py-2">
              {entry.display_name}
              {entry.gear_name && (
                <span className="block sm:hidden text-neutral-600 dark:text-neutral-400">{entry.gear_name}</span>
              )}
            </td>
            <td className="pl-2 text-right tabular-nums whitespace-nowrap">{fmtDuration(entry.elapsed_time_s)}</td>
            <td className="pl-3 sm:pl-6 whitespace-nowrap">{fmtDateCompact(entry.started_at)}</td>
            <td className="hidden sm:table-cell sm:w-1/2 pl-6 text-neutral-600 dark:text-neutral-400">
              {entry.gear_name ?? '–'}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
