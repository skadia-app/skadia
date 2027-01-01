import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { fetchActivities, fetchLatestTour } from '@/api/activities'
import { LatestTour } from '@/components/dashboard/LatestTour'
import { OpenTasks } from '@/components/dashboard/OpenTasks'
import { RecentActivities } from '@/components/dashboard/RecentActivities'
import { SectionError } from '@/components/dashboard/SectionError'
import { Skeleton } from '@/components/dashboard/Skeleton'
import { Today } from '@/components/dashboard/Today'
import { TOUR_PICTURE_SIZE } from '@/components/dashboard/TourPicture'
import { YearSummary } from '@/components/dashboard/YearSummary'

const RECENT = 5

export default function DashboardPage() {
  const { t } = useTranslation()
  const latest = useQuery({
    queryKey: ['activities', 'latest-tour'],
    queryFn: fetchLatestTour,
    staleTime: 2 * 60_000,
  })
  // One more, as the tour above is not repeated below.
  const recent = useQuery({
    queryKey: ['activities', 'dashboard-recent'],
    queryFn: () => fetchActivities(undefined, RECENT + 1),
    staleTime: 2 * 60_000,
  })

  if (recent.data?.total === 0) return <Welcome />

  const tour = latest.data
  const activities = recent.data?.activities.filter(({ id }) => id !== tour?.id).slice(0, RECENT)

  return (
    <div className="flex flex-col gap-12">
      <h1 className="sr-only">{t('dashboardPage.title')}</h1>

      {tour ? (
        <LatestTour tour={tour} />
      ) : latest.isPending ? (
        <Skeleton className={TOUR_PICTURE_SIZE} />
      ) : (
        latest.isError && <SectionError message={t('dashboardPage.errors.latestTour')} onRetry={latest.refetch} />
      )}

      {/* Which activities are shown here depends on the tour above. */}
      {recent.isPending || (activities && latest.isPending) ? (
        <Skeleton className="h-56" />
      ) : activities ? (
        activities.length > 0 && <RecentActivities activities={activities} />
      ) : (
        <SectionError message={t('dashboardPage.errors.recent')} onRetry={recent.refetch} />
      )}

      <div className="flex flex-col gap-12 *:min-w-0 *:flex-1 *:only:max-w-3xl empty:hidden lg:flex-row lg:gap-16">
        <Today />
        <OpenTasks />
      </div>

      <YearSummary />
    </div>
  )
}

/** Instead of all sections as long as there is no activity. */
function Welcome() {
  const { t } = useTranslation()
  return (
    <div className="mx-auto flex max-w-xl flex-col items-center py-20 text-center">
      <h1 className="text-3xl font-semibold tracking-tight text-balance text-neutral-900 dark:text-neutral-100">
        {t('dashboardPage.welcome.title')}
      </h1>
      <p className="mt-3 text-pretty text-neutral-600 dark:text-neutral-400">{t('dashboardPage.welcome.text')}</p>
      <Link
        to="/imports?view=import"
        className="mt-8 rounded-lg bg-accent-DEFAULT px-5 py-2.5 font-medium text-white hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-2 dark:focus-visible:ring-offset-neutral-950"
      >
        {t('dashboardPage.welcome.import')}
      </Link>
    </div>
  )
}
