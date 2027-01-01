import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { LatestTour as Tour } from '@/api/activities'
import { fmtDuration } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useAccountToday } from '@/providers/UserProvider'
import { activityDay, activityTitle } from './activityFacts'
import { TourPicture } from './TourPicture'

/** The newest tour outside: its track on the terrain, its profile and what it took. */
export function LatestTour({ tour }: { tour: Tour }) {
  const { t } = useTranslation()
  const today = useAccountToday()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const title = activityTitle(tour)
  const href = `/activities/${tour.id}`
  const { distance_m, elevation_gain_m, elevation_loss_m, deducted } = tour.without_lifts

  return (
    <section aria-label={t('dashboardPage.latestTour')}>
      <TourPicture key={tour.id} lines={tour.lines} href={href} />
      <h2 className="mt-5 text-2xl font-semibold tracking-tight text-balance wrap-anywhere text-neutral-900 sm:text-3xl dark:text-neutral-100">
        <Link to={href} className="hover:text-accent-DEFAULT">
          {title}
        </Link>
      </h2>
      <div className="mt-2 flex flex-wrap items-baseline gap-x-6 gap-y-1 text-[15px] text-neutral-600 dark:text-neutral-400">
        <span>{activityDay(tour, today)}</span>
        {!!elevation_gain_m && <Fact value={formatElevation(elevation_gain_m)}>{t('dashboardPage.ascent')}</Fact>}
        {!!elevation_loss_m && <Fact value={formatElevation(elevation_loss_m)}>{t('dashboardPage.descent')}</Fact>}
        {!!distance_m && <Fact value={formatDistance(distance_m)} />}
        {deducted && <span>{t('dashboardPage.withoutLifts')}</span>}
        {tour.moving_time_s != null && <Fact value={fmtDuration(tour.moving_time_s, 'hours')} />}
        {tour.max_elevation_m != null && (
          <span>
            {t('dashboardPage.highestPoint')} <Strong>{formatElevation(tour.max_elevation_m)}</Strong>
          </span>
        )}
      </div>
    </section>
  )
}

function Strong({ children }: { children: ReactNode }) {
  return <span className="font-semibold tabular-nums text-neutral-900 dark:text-neutral-100">{children}</span>
}

function Fact({ value, children }: { value: string; children?: ReactNode }) {
  return (
    <span>
      <Strong>{value}</Strong>
      {children && <> {children}</>}
    </span>
  )
}
