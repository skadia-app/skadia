import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { ActivitySummary } from '@/api/activitySummary'
import { fetchTrackPreviews } from '@/api/heatmap'
import { cn } from '@/lib/utils'
import { useAccountToday } from '@/providers/UserProvider'
import { activityTitle } from './activityFacts'
import { useMeasureText, type Measure } from './measures'
import { activityDay } from './relativeDay'
import { Row, Rows } from './Row'
import { ACTION_CLASS, Section } from './Section'
import { SectionError } from './SectionError'
import { TrackShape } from './TrackShape'

/** The newest activities with the shape of their tracks and the chosen measure. */
export function RecentActivities({
  activities,
  measure,
  note,
  columns = 1,
  className,
}: {
  activities: ActivitySummary[]
  measure: Measure
  /** A sentence below the heading. */
  note?: string
  /** With more than one they stand one after the other in each line. */
  columns?: 1 | 2 | 3
  className?: string
}) {
  const { t } = useTranslation()
  const today = useAccountToday()
  const text = useMeasureText()
  const ids = activities.map(({ id }) => id)
  const { data, isPending, isError, refetch } = useQuery({
    queryKey: ['activities', 'track-previews', ids],
    queryFn: () => fetchTrackPreviews(ids, { includeLine: true, includeNet: true }),
  })
  const previews = useMemo(() => new Map(data?.items.map(item => [item.id, item])), [data])

  /** The chosen measure, or else the duration. */
  function value(activity: ActivitySummary) {
    const net = measure !== 'time' && previews.get(activity.id)?.without_lifts
    const chosen =
      net && { distance: net.distance_m, ascent: net.elevation_gain_m, descent: net.elevation_loss_m }[measure]
    if (chosen) {
      const shown = text.value(measure, chosen)
      if (net.lifts_deducted?.[measure]) return `${shown} ${t('dashboardPage.withoutLifts')}`
      // An older server does not tell which value is smaller: the note stands on its own.
      return !net.lifts_deducted && net.deducted ? `${shown}, ${t('dashboardPage.withoutLifts')}` : shown
    }
    if (measure !== 'time' && isPending) return ''
    return activity.moving_time_s ? text.value('time', activity.moving_time_s) : ''
  }

  return (
    <Section
      title={t('dashboardPage.recent')}
      className={className}
      action={
        <Link to="/activities" className={ACTION_CLASS}>
          {t('dashboardPage.allActivities')}
        </Link>
      }
    >
      {note && <p className="text-[15px]/6 text-neutral-600 dark:text-neutral-400">{note}</p>}
      <Rows
        className={cn(
          columns > 1 && 'gap-x-10 md:grid md:grid-cols-2 xl:gap-x-[clamp(36px,3vw,64px)]',
          columns === 3 && 'xl:grid-cols-3',
        )}
      >
        {activities.map(activity => (
          <Row
            key={activity.id}
            to={`/activities/${activity.id}`}
            icon={<TrackShape activity={activity} preview={previews.get(activity.id)} pending={isPending} />}
            title={activityTitle(activity)}
            value={
              <span className="inline-block text-right first-letter:uppercase">
                {[activityDay(activity, today), value(activity)].filter(Boolean).join(', ')}
              </span>
            }
          />
        ))}
      </Rows>
      {isError && !data && <SectionError message={t('dashboardPage.errors.previews')} onRetry={refetch} />}
    </Section>
  )
}
