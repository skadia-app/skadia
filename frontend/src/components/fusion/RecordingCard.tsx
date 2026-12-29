import type { TFunction } from 'i18next'
import { memo, useId, useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { RecordingCase } from '@/api/importWizard'
import type { GroupOverview, RecordingOverlap, RecordingPreview } from '@/api/recordingGroups'
import { FALLBACK_LANGUAGE, isSupportedLanguage } from '@/i18n/languages'
import { displayActivityTitle } from '@/lib/activityTitle'
import { getSourceColor } from '@/lib/comparisonColors'
import { deviceLabel } from '@/lib/deviceUtils'
import { fmtActivityDateShort, fmtDuration, fmtNumber, fmtTime, formatList } from '@/lib/format'
import { activitySportTuple, sportConflictTupleLabel } from '@/lib/sportConflict'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import QueueMiniMap from './QueueMiniMap'
import { groupBlockersByRecording, RecordingBlockers } from './RecordingBlockers'

type Comparison = RecordingCase | GroupOverview

function overlapOf(value: Comparison): RecordingOverlap {
  if ('overlap' in value) return value.overlap
  const values = value.pairs.map(pair => pair.overlap_percent).filter(Number.isFinite)
  return {
    min_percent: values.length ? Math.min(...values) : null,
    max_percent: values.length ? Math.max(...values) : null,
    compared_pairs: values.length,
    possible_pairs: value.possible_pairs,
  }
}

function startRange(recordings: RecordingPreview[]) {
  const starts = recordings.map(r => Date.parse(r.started_at)).filter(Number.isFinite)
  return { first: Math.min(...starts), last: Math.max(...starts), count: starts.length }
}

// The largest gap within a group need not be a gap across the two sides.
function timeDifference(value: Comparison) {
  if ('recordings' in value) {
    const range = startRange(value.recordings)
    return range.count < 2 ? null : range.last - range.first
  }
  const [a, b] = value.sides.map(side => startRange(side.recordings))
  return a.count && b.count ? Math.max(a.last - b.first, b.last - a.first) : null
}

export function hasBothPrimaries(value: RecordingCase) {
  return value.kind === 'merge' && value.sides.every(side => side.group_id && side.recordings.some(r => r.is_primary))
}

function overlapText({ min_percent, max_percent }: RecordingOverlap, t: TFunction) {
  if (min_percent == null || max_percent == null) return t('recordingCards.unknown')
  const min = Math.round(min_percent)
  const max = Math.round(max_percent)
  let percent = min === max ? fmtNumber(min) : `${fmtNumber(min)}–${fmtNumber(max)}`
  // A stored pair always matches, even if sampling missed the short track.
  if (min === 0) {
    percent = max === 0 ? t('recordingCards.underOne') : t('recordingCards.fromUnderOne', { max: fmtNumber(max) })
  }
  return t(max < 50 ? 'recordingCards.partialOverlap' : 'recordingCards.overlap', { percent })
}

function Summary({ value, count }: { value: Comparison; count: number }) {
  const { t } = useTranslation()
  const overlap = overlapOf(value)
  const { compared_pairs, possible_pairs } = overlap
  const ms = timeDifference(value)
  const difference = ms == null ? '—' : ms < 60000 ? t('recordingCards.underMinute') : fmtDuration(ms / 1000, 'compact')
  return (
    <div className="text-sm text-neutral-600 dark:text-neutral-300">
      <p className="flex flex-wrap gap-x-2 gap-y-0.5">
        <span>{t('workshopOperations.duplicateReview.recordingCount', { count })}</span>
        <span className="text-balance">
          · {overlapText(overlap, t)}{' '}
          {compared_pairs > 0 &&
            compared_pairs < possible_pairs &&
            t('recordingCards.coverage', { count: compared_pairs, total: possible_pairs })}
        </span>
        <span>· {t('recordingCards.difference', { time: difference })}</span>
      </p>
      {'kind' in value && hasBothPrimaries(value) && <p className="mt-1">{t('recordingCards.double')}</p>}
    </div>
  )
}

function Tile({
  recording: r,
  index,
  blockers,
}: {
  recording: RecordingPreview
  index: number
  blockers?: RecordingCase['blockers']
}) {
  const { t, i18n } = useTranslation()
  const lang = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  return (
    <li className="min-w-0 rounded-lg border border-neutral-200 p-3 text-sm wrap-anywhere dark:border-neutral-700">
      <div className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1 text-xs">
        <span className="font-medium text-neutral-600 dark:text-neutral-300">
          {r.sport_type ? sportConflictTupleLabel(activitySportTuple(r), lang) : '—'}
        </span>
        <span className="flex flex-wrap gap-x-2 font-semibold">
          {r.is_primary && <span className="text-green-700 dark:text-green-400">{t('recordingCards.primary')}</span>}
          {r.is_fused && <span>{t('recordingCards.fused')}</span>}
        </span>
      </div>
      <p className="mt-1 font-semibold">{displayActivityTitle(r, t('common.untitled'))}</p>
      <p className="text-xs text-neutral-600 dark:text-neutral-300">
        {r.started_at && Number.isFinite(Date.parse(r.started_at)) ? (
          <time dateTime={r.started_at}>
            {fmtActivityDateShort(r.started_at, r.timezone)} {fmtTime(r.started_at, r.timezone)}
          </time>
        ) : (
          '—'
        )}
      </p>
      <div className="my-1 flex flex-wrap gap-x-3 tabular-nums">
        <span>
          <span className="sr-only">{t('analyticsTrainingStats.metrics.distance')} </span>
          {formatDistanceCompact(r.distance_m, 2)}
        </span>
        <span>
          <span className="sr-only">{t('analyticsTrainingStats.metrics.elevationGain')} </span>
          <span aria-hidden="true">↑ </span>
          {formatElevation(r.elevation_gain_m)}
        </span>
      </div>
      <div className="flex items-center gap-1.5 text-xs text-neutral-600 dark:text-neutral-300">
        {r.track_geojson && (
          <span
            aria-hidden="true"
            className="size-2.5 shrink-0 rounded-full"
            style={{ backgroundColor: getSourceColor(index) }}
          />
        )}
        {deviceLabel(r.recording_device_name ?? r.source_device, r.source, r.original_file_format) ?? '—'}
      </div>
      {blockers && <RecordingBlockers recording={r} blockers={blockers} />}
    </li>
  )
}

function Tiles({
  recordings,
  offset = 0,
  blockersByRecording,
}: {
  recordings: RecordingPreview[]
  offset?: number
  blockersByRecording?: ReturnType<typeof groupBlockersByRecording>
}) {
  return (
    <ul className="grid gap-2 sm:grid-cols-[repeat(auto-fit,minmax(min(100%,16rem),1fr))]">
      {recordings.map((r, i) => (
        <Tile key={r.id} recording={r} index={offset + i} blockers={blockersByRecording?.get(r.id)} />
      ))}
    </ul>
  )
}

/** Preview order is primary first, then start and ID, within each side. */
export const RecordingComparison = memo(function RecordingComparison({ value }: { value: Comparison }) {
  const { t } = useTranslation()
  const recordings = useMemo(
    () => ('recordings' in value ? value.recordings : value.sides.flatMap(side => side.recordings)),
    [value],
  )
  const blockersByRecording =
    'blocked' in value && value.blocked ? groupBlockersByRecording(recordings, value.blockers) : undefined
  return (
    <div className="space-y-3">
      <Summary value={value} count={recordings.length} />
      {'kind' in value && value.kind !== 'pair' ? (
        value.sides.map((side, i) => (
          <div key={side.group_id ?? 'single'}>
            {side.group_id && (
              <Link
                className="mb-1.5 inline-block text-sm font-medium text-accent-DEFAULT underline underline-offset-2"
                to={`/activities/group/${side.group_id}`}
              >
                {value.kind === 'merge'
                  ? t('groupMerge.group', { number: i + 1 })
                  : t('workshopOperations.fusionQueue.groupBadge')}
              </Link>
            )}
            <Tiles
              recordings={side.recordings}
              offset={i ? value.sides[0].recordings.length : 0}
              blockersByRecording={blockersByRecording}
            />
          </div>
        ))
      ) : (
        <Tiles recordings={recordings} blockersByRecording={blockersByRecording} />
      )}
      <QueueMiniMap recordings={recordings} />
      {/* An older response names no recordings. */}
      {blockersByRecording?.size === 0 && <p className="text-sm">{t('recordingCards.blocked')}</p>}
    </div>
  )
})

export const secondaryButton =
  'cursor-pointer rounded-lg border border-neutral-300 px-3 py-2 text-sm font-medium text-neutral-700 transition-colors hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800'

export function RecordingCard({ value, children }: { value: Comparison; children: ReactNode }) {
  const { t } = useTranslation()
  const heading = useId()
  const first = 'recordings' in value && value.recordings[0]
  return (
    <article
      aria-labelledby={heading}
      className="min-w-0 rounded-xl border border-neutral-200 bg-white p-3 text-neutral-900 wrap-anywhere [content-visibility:auto] [contain-intrinsic-size:auto_440px] sm:p-4 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-100"
    >
      <h3 id={heading} className="mb-1 text-base font-semibold">
        {first ? displayActivityTitle(first, t('common.untitled')) : t('recordingCards.question')}
        {'sides' in value && (
          <span className="sr-only">
            {' '}
            {formatList(value.sides.map(side => displayActivityTitle(side.recordings[0], t('common.untitled'))))}
          </span>
        )}
      </h3>
      <RecordingComparison value={value} />
      <div className="mt-3">{children}</div>
    </article>
  )
}
