import { useTranslation } from 'react-i18next'
import type { RidgeTour, RidgeWeek, YearRidge } from '@/api/analytics'
import { yearOf } from '@/lib/accountDay'
import { activityTitle } from './activityFacts'
import { MeasureSwitch } from './MeasureSwitch'
import { MEASURES, useMeasureText, type Measure } from './measures'
import { longDate } from './relativeDay'
import { RidgeChart } from './RidgeChart'
import { Row, Rows } from './Row'
import { Section } from './Section'
import { trainingSums } from './TrainingWeek'
import { useScrub } from './useScrub'
import { biggestTour, weekMiddle, weekOf, WEEKS, weekStart } from './yearRidge'

/** How many years a week is compared in. */
const WEEK_YEARS = 3

/** The shown year among all others: its sums, its weeks and what was done in one of them. */
export function YearSection({
  ridge,
  measures,
  measure,
  onMeasure,
}: {
  ridge: YearRidge
  measures: readonly Measure[]
  measure: Measure
  onMeasure: (measure: Measure) => void
}) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const { year, total } = ridge.years[0]
  const running = year === yearOf(ridge.today)
  const scrub = useScrub(WEEKS, weekMiddle, 1, running ? weekOf(ridge.today) : WEEKS.length)
  const week = scrub.point ?? WEEKS.length

  const title = t('dashboardPage.year', { year })
  const before = ridge.years.find(other => other.year === year - 1)
  const earlier = before && (running ? before.same_day : before.total)
  const compared = earlier && earlier.activities > 0 ? trainingSums(earlier) : null
  const sums = trainingSums(total)
  // The note belongs to the comparison: it also counts if only the earlier total is smaller.
  const deducted = Object.fromEntries(MEASURES.map(key => [key, sums.deducted[key] || compared?.deducted[key]]))

  const sumOf = (of: { total: YearRidge['years'][number]['total'] }) => trainingSums(of.total)[measure]
  // Of two equal years the newer one.
  const strongest = ridge.years.reduce((best, other) => (sumOf(other) > sumOf(best) ? other : best))
  const facts =
    ridge.years.length > 1
      ? [
          // While the year runs, the switch compares with a part of the year before.
          running &&
            before &&
            before !== strongest &&
            t('dashboardPage.ridge.whole', { year: before.year, value: text.total(measure, sumOf(before)) }),
          sumOf(strongest) > 0 &&
            t('dashboardPage.ridge.strongest', {
              year: strongest.year,
              value: text.total(measure, sumOf(strongest)),
            }),
          ridge.years.some(other => trainingSums(other.total).deducted[measure]) &&
            t('dashboardPage.ridge.withoutLifts'),
        ].filter(Boolean)
      : []

  const weekTitle = t('dashboardPage.ridge.week', { day: longDate(weekStart(year, week)) })
  const inWeek: { year: number; data: RidgeWeek }[] = []
  for (const other of ridge.years) {
    const data = other.weeks.find(one => one.week === week)
    if (data) inWeek.push({ year: other.year, data })
    if (inWeek.length === WEEK_YEARS) break
  }
  const rows = inWeek.map(({ year, data }) => ({
    year,
    tour: biggestTour(ridge, data, measure),
    single: data.activities === 1,
    value: t('dashboardPage.yearBefore', { year, value: text.noted(measure, trainingSums(data)) }),
  }))
  // By what the tour was chosen, see biggestTour. Without any ascent or descent the distance decided.
  const chosenBy = measure === 'descent' ? 'descent' : 'ascent'
  const named = (tour: RidgeTour) => {
    const title = activityTitle(tour)
    if (trainingSums(tour)[chosenBy] === 0) return t('dashboardPage.ridge.biggest', { title })
    return chosenBy === 'descent'
      ? t('dashboardPage.ridge.mostDescent', { title })
      : t('dashboardPage.ridge.mostAscent', { title })
  }

  return (
    <Section title={title}>
      <div className="mt-1">
        <MeasureSwitch
          label={title}
          measures={measures}
          chosen={measure}
          onChoose={onMeasure}
          sums={{ ...sums, deducted }}
          large
          detail={key =>
            compared
              ? t(running ? 'dashboardPage.yearBeforeSameDay' : 'dashboardPage.yearBefore', {
                  year: year - 1,
                  value: text.total(key, compared[key]),
                })
              : undefined
          }
        />
      </div>
      {facts.length > 0 && (
        <p className="mt-2 text-[13px]/5 tabular-nums text-neutral-600 dark:text-neutral-400">{facts.join(' ')}</p>
      )}
      <div className="mt-4">
        <RidgeChart
          ridge={ridge}
          measure={measure}
          week={week}
          weekText={[weekTitle, ...rows.map(({ value }) => value)].join(', ')}
          scrub={scrub}
        />
      </div>
      <h3 className="mt-5 text-[15px]/6 font-semibold text-neutral-900 dark:text-neutral-100">{weekTitle}</h3>
      {/* Keeps its height, so that the page does not move while weeks are chosen. */}
      <div className="min-h-[154px] md:min-h-[58px]">
        {rows.length > 0 ? (
          <Rows className="gap-x-10 md:grid md:grid-cols-3 xl:gap-x-[clamp(36px,3vw,64px)]">
            {rows.map(({ year, tour, single, value }) => (
              <Row
                key={year}
                to={tour && `/activities/${tour.id}`}
                title={value}
                detail={tour && (single ? activityTitle(tour) : named(tour))}
              />
            ))}
          </Rows>
        ) : (
          <p className="mt-2 text-[15px] text-neutral-600 dark:text-neutral-400">{t('dashboardPage.ridge.noWeek')}</p>
        )}
      </div>
    </Section>
  )
}
