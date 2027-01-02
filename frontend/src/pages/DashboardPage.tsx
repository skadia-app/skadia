import type { ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { fetchActivities, fetchLatest } from '@/api/activities'
import { fetchHRVToday, fetchRecentTraining, fetchYearRidge } from '@/api/analytics'
import { arrange, type Arrangement, type Part } from '@/components/dashboard/arrangement'
import { EarlierYears } from '@/components/dashboard/EarlierYears'
import { FirstSummits } from '@/components/dashboard/FirstSummits'
import { Hrv } from '@/components/dashboard/Hrv'
import { hasPicture, isFlatTour, LatestSection, PICTURE_SIZE } from '@/components/dashboard/LatestSection'
import { MEASURES, useMeasure } from '@/components/dashboard/measures'
import { OpenTasks, useOpenTasks } from '@/components/dashboard/OpenTasks'
import { Readiness } from '@/components/dashboard/Readiness'
import { RecentActivities } from '@/components/dashboard/RecentActivities'
import { SectionError } from '@/components/dashboard/SectionError'
import { Skeleton } from '@/components/dashboard/Skeleton'
import { TrainingWeek, trainingSums } from '@/components/dashboard/TrainingWeek'
import { useReadinessToday } from '@/components/dashboard/useReadinessToday'
import { useRemember, useRememberedLayout } from '@/components/dashboard/useRememberedLayout'
import { useWeight, Weight } from '@/components/dashboard/Weight'
import { YearSection } from '@/components/dashboard/YearSection'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { cn } from '@/lib/utils'
import { useAccountToday } from '@/providers/UserProvider'

/** Rows of a list, and on high screens with three columns. */
const ROWS = 4
const MANY_ROWS = 6
const HIGH_SCREEN = '(min-width: 80rem) and (min-height: 1100px)'

const COLUMNS = { 1: undefined, 2: 'xl:col-span-2', 3: 'xl:col-span-3' }

const THREE_COLUMNS = '(min-width: 80rem)'
/** The order below three columns, the same for every account. */
const PARTS: readonly Part[] = ['readiness', 'hrv', 'weight', 'training', 'recent', 'open']
/** Takes both of two columns. */
const WIDE = 'md:col-span-2 xl:col-span-1'

export default function DashboardPage() {
  const { t } = useTranslation()
  const today = useAccountToday()
  const threeColumns = useMediaQuery(THREE_COLUMNS, true)
  const rows = useMediaQuery(HIGH_SCREEN) ? MANY_ROWS : ROWS
  const { measure: wanted, setMeasure } = useMeasure()
  const { key, remembered } = useRememberedLayout()

  const latest = useQuery({ queryKey: ['activities', 'latest-tour'], queryFn: fetchLatest, staleTime: 2 * 60_000 })
  // One more, as the activity above is not repeated below.
  const recent = useQuery({
    queryKey: ['activities', 'dashboard-recent'],
    queryFn: () => fetchActivities(undefined, MANY_ROWS + 1),
    staleTime: 2 * 60_000,
  })
  const training = useQuery({
    // The days change at midnight.
    queryKey: ['activities', 'recent-training', today],
    queryFn: fetchRecentTraining,
    staleTime: 2 * 60_000,
  })
  const hrv = useQuery({ queryKey: ['analytics', 'hrv-today'], queryFn: fetchHRVToday, staleTime: 5 * 60_000 })
  const readiness = useReadinessToday()
  const weight = useWeight()
  const open = useOpenTasks()
  const ridge = useQuery({
    queryKey: ['activities', 'year-ridge', today],
    queryFn: fetchYearRidge,
    staleTime: 2 * 60_000,
  })

  const mean = hrv.data?.mean_ms ?? null
  const trained = training.data && training.data.total.activities > 0
  const flat = latest.data && !!latest.data.tour && isFlatTour(latest.data.tour)
  const anyWeight = weight.points && weight.points.length > 0
  const anyOpen = open.tasks.length > 0 || open.failed.length > 0
  const foundTasks = anyOpen ? Math.max(1, Math.min(rows, open.tasks.length)) : 0
  useRemember(key, {
    picture: latest.data && hasPicture(latest.data),
    readiness: readiness.state === 'value' ? true : readiness.state === 'none' ? false : undefined,
    hrv: hrv.data && mean !== null,
    weight: anyWeight,
    tasks: open.pending ? undefined : foundTasks,
    training: trained,
    flat,
  })

  if (recent.data?.total === 0) return <Welcome />

  // What is not known yet stands where it stood the last time; an error does not count as missing.
  const picture = latest.data ? hasPicture(latest.data) : (remembered.picture ?? true)
  const expectsReadiness = readiness.state === 'calculating' || readiness.state === 'waiting'
  const showReadiness =
    readiness.state === 'value' ||
    readiness.state === 'error' ||
    (expectsReadiness && remembered.readiness === true) ||
    (readiness.state === 'pending' && remembered.readiness !== false)
  const showHrv = hrv.data ? mean !== null : hrv.isError || remembered.hrv !== false
  const tasks = open.pending ? Math.max(foundTasks, remembered.tasks ?? rows) : foundTasks
  const health = showReadiness || showHrv
  const gauges = showReadiness && showHrv ? 2 : health ? 1 : 0

  const week = training.data && trainingSums(training.data.total)
  const shownYear = ridge.data?.years.at(0)
  // The ranges also show what only an earlier year has.
  const years = ridge.data?.years.map(({ total }) => trainingSums(total))
  // As long as a part is loading, the chosen measure may still come.
  const loading = training.isPending || ridge.isPending
  const measures = MEASURES.filter(
    option =>
      option === 'time' || !!week?.[option] || years?.some(sums => sums[option] > 0) || (loading && option === wanted),
  )
  const measure = measures.includes(wanted) ? wanted : 'time'
  const switching = { measures, measure, onMeasure: setMeasure }

  const shown = latest.data?.tour ?? latest.data?.activity
  const others = recent.data?.activities.filter(({ id }) => id !== shown?.id)
  // Without any training one sentence above the further activities is enough.
  const showTraining = trained ?? (training.isError || remembered.training !== false)

  // An error or a list that is still loading takes its place as well.
  const arrangement = arrange({
    picture,
    gauges,
    weight: anyWeight ?? (weight.failed || remembered.weight === true),
    training: showTraining,
    tasks,
    recent: others?.length !== 0,
  })
  /** Readiness and HRV share the height of the picture. */
  const filled = picture && gauges === 2
  /** The further activities have all columns for themselves that are left. */
  const taken = arrangement.below.find(([part]) => part === 'recent')?.[1]
  const wide = threeColumns ? taken === 3 || (taken === 2 && !filled && arrangement.below.length === 1) : !showTraining
  const activities = others?.slice(0, wide ? MANY_ROWS : rows)
  // Next to both gauges the height of the picture is free, and a flat tour has little to show.
  const low = filled ? (flat ?? remembered.flat === true) : !arrangement.high

  /** In three columns the sections at the side are divided by lines. */
  const side =
    'xl:not-first:border-t xl:not-first:border-neutral-200 xl:not-first:pt-4 xl:dark:not-first:border-neutral-800'
  const gauge = cn('flex flex-col', filled && 'xl:min-h-0 xl:flex-1', side)
  const alone = !(showReadiness && showHrv) && 'md:col-span-2'

  const readinessSection =
    showReadiness &&
    (readiness.state === 'pending' ? (
      <Skeleton key="readiness" className={cn('h-44', filled && 'xl:h-auto xl:min-h-36 xl:flex-1', alone)} />
    ) : (
      <Readiness key="readiness" readiness={readiness} className={cn(gauge, alone)} />
    ))
  const hrvSection =
    showHrv &&
    (hrv.data && mean !== null ? (
      <Hrv key="hrv" hrv={hrv.data} mean={mean} className={cn(gauge, alone)} />
    ) : hrv.isError ? (
      <div key="hrv" className={cn(side, alone)}>
        <SectionError message={t('dashboardPage.errors.hrv')} onRetry={() => void hrv.refetch()} />
      </div>
    ) : (
      <Skeleton key="hrv" className={cn('h-44', filled && 'xl:h-auto xl:min-h-36 xl:flex-1', alone)} />
    ))
  const weightSection = (weight.failed || anyWeight) && (
    <Weight key="weight" weight={weight} className={cn(side, WIDE)} />
  )
  const openSection =
    tasks > 0 &&
    (anyOpen ? (
      <OpenTasks key="open" open={open} rows={rows} className={cn(WIDE, !filled && health && 'xl:mt-4')} />
    ) : (
      <Skeleton key="open" className={cn('h-56', WIDE)} />
    ))

  const besideSide = picture && !filled && arrangement.sideRows === 'first' && arrangement.below.length > 0
  const latestSection = (columns: string): ReactNode =>
    latest.data ? (
      shown && (
        <LatestSection key="latest" latest={latest.data} className={cn('md:col-span-2', columns, besideSide && LOW)} />
      )
    ) : (
      <div key="latest" className={cn('flex flex-col md:col-span-2', columns, besideSide && LOW)}>
        {latest.isPending ? (
          <Skeleton className={cn(picture ? PICTURE_SIZE : 'h-8 max-w-md')} />
        ) : (
          <SectionError message={t('dashboardPage.errors.latest')} onRetry={() => void latest.refetch()} />
        )}
      </div>
    )
  const trainingSection = (columns?: string): ReactNode =>
    training.data ? (
      <TrainingWeek
        key="training"
        training={training.data}
        {...switching}
        // Alone at the side it takes the height that is left.
        className={cn(!filled && 'xl:max-h-[360px] xl:flex-1', picture && !filled && health && 'xl:mt-4', columns)}
      />
    ) : training.isPending ? (
      <Skeleton key="training" className={cn('h-56', columns)} />
    ) : (
      <div key="training" className={cn(columns)}>
        <SectionError message={t('dashboardPage.errors.training')} onRetry={() => void training.refetch()} />
      </div>
    )
  const recentSection = (columns?: string): ReactNode =>
    // Which activities are shown depends on the one above.
    recent.isPending || (activities && latest.isPending) ? (
      <Skeleton key="recent" className={cn('h-56', !showTraining && WIDE, columns)} />
    ) : activities ? (
      activities.length > 0 && (
        <RecentActivities
          key="recent"
          activities={activities}
          measure={measure}
          note={showTraining || !training.data ? undefined : t('dashboardPage.noTraining')}
          columns={wide ? (threeColumns && taken === 3 ? 3 : 2) : 1}
          className={cn(!showTraining && WIDE, columns)}
        />
      )
    ) : (
      <div key="recent" className={cn(!showTraining && WIDE, columns)}>
        <SectionError message={t('dashboardPage.errors.recent')} onRetry={() => void recent.refetch()} />
      </div>
    )

  const sections: Record<Part, (columns?: string) => ReactNode> = {
    readiness: () => readinessSection,
    hrv: () => hrvSection,
    weight: () => weightSection,
    training: trainingSection,
    recent: recentSection,
    open: () => openSection,
  }
  const sideGap = filled ? 'xl:gap-4' : health ? 'xl:gap-6' : 'xl:gap-8'

  return (
    <div className="flex flex-col gap-11 xl:gap-8">
      <h1 className="sr-only">{t('dashboardPage.title')}</h1>
      <div
        className={cn(
          'grid grid-cols-1 gap-x-10 gap-y-11 md:grid-cols-2 xl:grid-cols-3 xl:gap-x-[clamp(36px,3vw,64px)] xl:gap-y-8',
          picture && pictureRows(arrangement, { filled, low, many: rows === MANY_ROWS }),
          // The side is higher than both rows together.
          !picture && 'xl:grid-rows-[auto_1fr]',
        )}
      >
        {latestSection(COLUMNS[arrangement.latest])}
        {/* The order of the page is that on the screen, so that keyboard and screen reader follow it. */}
        {threeColumns ? (
          <>
            {arrangement.side.length > 0 && (
              <div
                className={cn(
                  'flex min-h-0 min-w-0 flex-col',
                  sideGap,
                  arrangement.sideRows === 'both' && 'xl:row-span-2',
                )}
              >
                {arrangement.side.map(part => sections[part]())}
              </div>
            )}
            {arrangement.below.map(([part, columns]) => sections[part](COLUMNS[columns]))}
          </>
        ) : (
          PARTS.filter(part => part !== 'training' || showTraining).map(part => sections[part]())
        )}
      </div>

      {ridge.data ? (
        shownYear && (
          <>
            <YearSection ridge={ridge.data} {...switching} />
            <div className="grid gap-x-10 gap-y-11 empty:hidden md:grid-cols-2 xl:gap-x-[clamp(36px,3vw,64px)]">
              <FirstSummits year={shownYear.year} />
              <EarlierYears ridge={ridge.data} measure={measure} />
            </div>
          </>
        )
      ) : ridge.isPending ? (
        <Skeleton className="h-96" />
      ) : (
        <SectionError message={t('dashboardPage.errors.year')} onRetry={() => void ridge.refetch()} />
      )}
    </div>
  )
}

/** The height of a low picture with its title. */
const LOW = 'xl:h-[clamp(384px,calc(100dvh-512px),460px)]'

/**
 * The heights of the rows with a picture. Both fit into the window and, where it
 * is high enough, the year below as well. A low window scrolls instead of
 * squeezing them.
 */
function pictureRows(
  { sideRows, below }: Arrangement,
  { filled, low, many }: { filled: boolean; low: boolean; many: boolean },
): string {
  // The side alone can be higher than the picture, for example with all open tasks.
  if (!filled && sideRows === 'first') {
    return 'xl:grid-rows-[minmax(clamp(384px,calc(100dvh-512px),460px),auto)_auto]'
  }
  return cn(
    low
      ? 'xl:grid-rows-[clamp(384px,calc(100dvh-512px),460px)_minmax(var(--below,0px),auto)]'
      : many
        ? 'xl:grid-rows-[clamp(384px,calc(100dvh-610px),820px)_minmax(var(--below,0px),auto)]'
        : 'xl:grid-rows-[max(384px,calc(100dvh-348px))_minmax(var(--below,0px),auto)] xl:[@media(min-height:896px)]:grid-rows-[calc(100dvh-512px)_minmax(var(--below,0px),auto)]',
    // The place of the lists, also while they load.
    filled && below.length > 1 && (many ? 'xl:[--below:328px]' : 'xl:[--below:220px]'),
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
