import { useTranslation } from 'react-i18next'
import LifetimeStats from '@/components/analytics/stats/LifetimeStats'
import EddingtonChart from '@/components/analytics/stats/EddingtonChart'
import DistributionCharts from '@/components/analytics/stats/DistributionCharts'
import YearlyOverview from '@/components/analytics/stats/YearlyOverview'
import StreaksDisplay from '@/components/analytics/stats/StreaksDisplay'
import { PanelFilterNote } from '@/components/analytics/filters/FilterNotes'

export default function StatsTab() {
  const { t } = useTranslation()
  return (
    <div className="space-y-8">
      {/* Lifetime Stats — full width, highlighted */}
      <section className="rounded-2xl border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50 p-5">
        <h2 className="text-base font-bold text-neutral-900 dark:text-neutral-100 mb-4">
          {t('analyticsStats.lifetimeStats')}
        </h2>
        <PanelFilterNote tab="stats" panel="LifetimeStats" className="mb-2" />
        <LifetimeStats />
      </section>

      {/* Eddington + Streaks — 2-column grid */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        <section className="rounded-2xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5">
          <PanelFilterNote tab="stats" panel="EddingtonChart" className="mb-2" />
          <EddingtonChart />
        </section>
        <section className="rounded-2xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5">
          <PanelFilterNote tab="stats" panel="StreaksDisplay" className="mb-2" />
          <StreaksDisplay />
        </section>
      </div>

      {/* Distribution Charts — full width */}
      <section className="rounded-2xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-5">
        <PanelFilterNote tab="stats" panel="DistributionCharts" className="mb-2" />
        <DistributionCharts />
      </section>

      {/* Yearly Overview — full width */}
      <section>
        <h2 className="text-base font-bold text-neutral-900 dark:text-neutral-100 mb-4">
          {t('analyticsStats.yearlyOverview')}
        </h2>
        <PanelFilterNote tab="stats" panel="YearlyOverview" className="mb-2" />
        <YearlyOverview />
      </section>
    </div>
  )
}
