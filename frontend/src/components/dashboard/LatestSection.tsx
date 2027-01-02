import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { Latest, LatestActivity, LatestTour } from '@/api/activities'
import { fmtDuration } from '@/lib/format'
import { formatSpeedValue } from '@/lib/sportFieldLabels'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { useAccountToday } from '@/providers/UserProvider'
import { activityTitle } from './activityFacts'
import { PulseChart } from './PulseChart'
import { activityDay } from './relativeDay'
import { TourPicture } from './TourPicture'
import { elevationRange, isFlat } from './tourView'

/** With more ascent a tour is no flat one, even if its highest point is low. */
const FLAT_ASCENT_M = 200

/** The size of the picture, and of its placeholder. */
export const PICTURE_SIZE =
  '-mx-4 h-[300px] sm:mx-0 sm:h-[360px] sm:rounded-t-[14px] md:h-[420px] xl:h-auto xl:min-h-0 xl:flex-1'
const CURVE_SIZE = 'h-[220px] md:h-[300px] xl:h-auto xl:min-h-0 xl:flex-1'

interface Fact {
  value: string
  label?: string
}

/** Whether there is a picture or a curve above the title. */
export const hasPicture = ({ tour, activity }: Latest) => !!tour || !!activity?.pulse

/** Whether a tour has neither mountains nor much ascent. */
export const isFlatTour = ({ lines, without_lifts }: LatestTour) =>
  isFlat(elevationRange(lines)) && (without_lifts.elevation_gain_m ?? 0) <= FLAT_ASCENT_M

/** The newest tour, or else the newest activity. */
export function LatestSection({ latest: { tour, activity }, className }: { latest: Latest; className?: string }) {
  const { t } = useTranslation()
  const shown = tour ?? activity
  if (!shown) return null
  const href = `/activities/${shown.id}`

  return (
    <section
      aria-label={t(tour ? 'dashboardPage.latestTour' : 'dashboardPage.latestActivity')}
      className={cn('flex min-w-0 flex-col', className)}
    >
      {tour && <TourPicture key={tour.id} lines={tour.lines} href={href} className={PICTURE_SIZE} />}
      {!tour && activity?.pulse && <PulseChart key={activity.id} pulse={activity.pulse} className={CURVE_SIZE} />}
      <div
        className={cn(
          'flex flex-col gap-x-8 gap-y-1.5 xl:flex-row xl:flex-wrap xl:items-baseline xl:justify-between',
          (tour || activity?.pulse) && 'mt-4 xl:mt-3.5',
        )}
      >
        <h2 className="line-clamp-2 min-w-0 text-[25px]/8 font-semibold tracking-tight wrap-anywhere text-neutral-900 xl:line-clamp-1 dark:text-neutral-100">
          <Link to={href} className="hover:underline" title={activityTitle(shown)}>
            {activityTitle(shown)}
          </Link>
        </h2>
        {tour ? <TourFacts tour={tour} /> : <ActivityFacts activity={activity!} />}
      </div>
    </section>
  )
}

function TourFacts({ tour }: { tour: LatestTour }) {
  const { t } = useTranslation()
  const { options, formatDistance, formatElevation } = useUnitFormatters()
  const { distance_m, elevation_gain_m, elevation_loss_m, lifts_deducted: lifts, deducted: any } = tour.without_lifts
  const flat = isFlatTour(tour)
  // Of the two values next to it: the recorded average often includes the breaks.
  // The time includes lift rides, so without their distance there is none.
  const shortened = lifts ? lifts.distance : any
  const speed = !shortened && distance_m && tour.moving_time_s ? distance_m / tour.moving_time_s : 0

  // An older server does not tell which values are smaller.
  const deducted = lifts ? lifts.distance || lifts.ascent || (!flat && lifts.descent) : any

  return (
    <Facts
      activity={tour}
      note={deducted ? t('dashboardPage.withoutLifts') : undefined}
      facts={[
        !!distance_m && { value: formatDistance(distance_m) },
        flat &&
          speed > 0 && {
            value: formatSpeedValue(speed, tour.sport_type, undefined, options),
            label: t('dashboardPage.onAverage'),
          },
        !!elevation_gain_m && { value: formatElevation(elevation_gain_m), label: t('dashboardPage.ascent') },
        !flat && !!elevation_loss_m && { value: formatElevation(elevation_loss_m), label: t('dashboardPage.descent') },
        !!tour.moving_time_s && { value: fmtDuration(tour.moving_time_s, 'hours') },
      ]}
    />
  )
}

function ActivityFacts({ activity }: { activity: LatestActivity }) {
  const { t } = useTranslation()
  const { moving_time_s, avg_heart_rate, max_heart_rate } = activity
  return (
    <Facts
      activity={activity}
      facts={[
        !!moving_time_s && { value: fmtDuration(moving_time_s, 'hours') },
        !!avg_heart_rate && { value: `${Math.round(avg_heart_rate)} bpm`, label: t('dashboardPage.onAverage') },
        !!max_heart_rate && { value: `${max_heart_rate} bpm`, label: t('dashboardPage.atMost') },
      ]}
    />
  )
}

function Facts({
  activity,
  facts,
  note,
}: {
  activity: LatestTour | LatestActivity
  facts: (Fact | false)[]
  note?: string
}) {
  const today = useAccountToday()
  return (
    <p className="flex flex-wrap items-baseline gap-x-4 gap-y-0.5 text-[15px]/6 text-neutral-600 2xl:gap-x-7 dark:text-neutral-400">
      <span className="first-letter:uppercase inline-block">{activityDay(activity, today)}</span>
      {facts.map(fact => fact && <FactText key={fact.value + fact.label} {...fact} />)}
      {note && <span>{note}</span>}
    </p>
  )
}

function FactText({ value, label }: Fact): ReactNode {
  return (
    <span className="whitespace-nowrap">
      <span className="font-semibold tabular-nums text-neutral-900 dark:text-neutral-100">{value}</span>
      {label && ` ${label}`}
    </span>
  )
}
