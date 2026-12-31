import type { ReactNode } from 'react'
import { Trans, useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import { fmtDuration } from '@/lib/format'
import { fmtTimeGap } from '@/lib/segmentEffortPlaces'
import { cn } from '@/lib/utils'

export interface SegmentStandingProps {
  /** Own place on the leaderboard; missing without an entry. */
  place?: number
  /** Number of people on the leaderboard. */
  people?: number
  /** Fastest own time, private ones included; missing when no own time is ranked. */
  bestTime?: number
  /** Time of the own leaderboard entry. */
  entryTime?: number
  /** Seconds behind the time in first place. */
  gap?: number
  /** All own times on the selected course, unranked ones included. */
  ownTimes: number
  /** The figures still belong to the course chosen before. */
  isOutdated?: boolean
  /** The leaderboard is being read for this selection. */
  isLoading?: boolean
  /** The leaderboard could not be read. */
  isError?: boolean
  onRetry?: () => void
}

/** The own figures in the header of a segment, for the selected sport, direction and course. */
export function SegmentStanding(props: SegmentStandingProps) {
  const { t } = useTranslation()
  const { bestTime, ownTimes, isOutdated } = props
  if (ownTimes === 0) return null
  return (
    <dl
      aria-busy={isOutdated}
      className={cn(
        'grid grid-cols-2 gap-x-4 gap-y-3 transition-opacity sm:flex sm:flex-wrap sm:gap-x-9',
        isOutdated && 'opacity-50',
      )}
    >
      <Place {...props} />
      {bestTime != null && <Figure label={t('segmentDetail.standing.best')}>{fmtDuration(bestTime)}</Figure>}
      <Gap {...props} />
      <Figure label={t('segmentDetail.standing.ownTimes')}>{ownTimes}</Figure>
    </dl>
  )
}

function Place({ place, people, bestTime, entryTime, isLoading, isError, onRetry }: SegmentStandingProps) {
  const { t } = useTranslation()
  const label = t('segmentDetail.standing.place')
  if (place == null) {
    if (isLoading) return <LoadingFigure label={label} />
    if (!isError) return null
    return (
      <Figure label={label} valueClass="text-sm text-neutral-700 dark:text-neutral-300">
        <span role="alert">{t('segmentsList.leaderboard.failed')}</span>{' '}
        <button type="button" onClick={onRetry} className="cursor-pointer text-accent-DEFAULT hover:underline">
          {t('common.retry')}
        </button>
      </Figure>
    )
  }
  if (!people || people < 2) return null
  // The own best time can be private; the place then belongs to a slower one.
  const slower = entryTime != null && bestTime != null && entryTime > bestTime
  return (
    <Figure label={slower ? t('segmentDetail.standing.placeWithTime', { time: fmtDuration(entryTime) }) : label}>
      <Trans
        i18nKey="segmentDetail.standing.ofPeople"
        count={people}
        values={{ place }}
        components={{ people: <span className="text-sm font-normal text-neutral-700 dark:text-neutral-300" /> }}
      />
    </Figure>
  )
}

function Gap({ place, people, gap, isLoading }: SegmentStandingProps) {
  const { t } = useTranslation()
  const label = t('segmentDetail.standing.gap')
  if (place == null) return isLoading ? <LoadingFigure label={label} /> : null
  if (place < 2 || gap == null || !people || people < 2) return null
  return <Figure label={label}>{fmtTimeGap(gap)}</Figure>
}

const VALUE_CLASS = 'text-xl font-semibold tabular-nums text-neutral-900 dark:text-neutral-100'

/** The label comes first for screen readers and stands below the value. */
function Figure({
  label,
  valueClass = VALUE_CLASS,
  children,
}: {
  label: string
  valueClass?: string
  children: ReactNode
}) {
  return (
    <div className="flex min-w-0 flex-col-reverse justify-end">
      <dt className="text-xs text-neutral-500 dark:text-neutral-400">{label}</dt>
      <dd className={valueClass}>{children}</dd>
    </div>
  )
}

function LoadingFigure({ label }: { label: string }) {
  const { t } = useTranslation()
  return (
    <Figure label={label}>
      <span role="status" className="flex h-7 items-center text-neutral-400">
        <Spinner />
        <span className="sr-only">{t('segmentsList.leaderboard.loading')}</span>
      </span>
    </Figure>
  )
}
