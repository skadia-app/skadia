import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivities } from '@/api/activities'
import { fetchMaintenanceAlerts } from '@/api/gear'
import type { MaintenanceAlert } from '@/api/types'
import { useImportQueueCount } from '@/hooks/useImportQueueCount'
import { useOpenValueReviewCount } from '@/hooks/useOpenValueReviewCount'
import { useMaintenanceAlertText } from '@/lib/maintenanceAlertText'
import { Row, Rows } from './Row'
import { ACTION_CLASS, Section } from './Section'
import { failedSources, SourceErrors } from './SectionError'

/** The server names no more alerts than this. */
const MOST_ALERTS = 20

interface Task {
  key: string
  to: string
  title: string
  detail?: string
  value?: string
}

/** What waits for the user, the most urgent first. */
export function useOpenTasks() {
  const { t } = useTranslation()
  const alertText = useMaintenanceAlertText()
  const maintenance = useQuery({ queryKey: ['maintenance-alerts'], queryFn: () => fetchMaintenanceAlerts() })
  const imports = useImportQueueCount()
  const lifts = useQuery({
    queryKey: ['activities', 'lift-review-open-count'],
    queryFn: async () => (await fetchActivities(undefined, 1, undefined, undefined, { liftReview: 'pending' })).total,
    staleTime: 60_000,
  })
  const values = useOpenValueReviewCount()

  const alerts = maintenance.data ?? []
  const maintain = (wanted: (alert: MaintenanceAlert) => boolean): Task[] =>
    alerts.filter(wanted).map(alert => {
      const { subject, name, progress, state, href } = alertText(alert)
      const gear = alert.component_id && alert.gear_id ? alert.gear_name : ''
      return {
        key: alert.interval_id,
        to: href,
        title: `${subject}: ${name}`,
        detail: [gear, progress].filter(Boolean).join(', '),
        value: state,
      }
    })

  const tasks: Task[] = [
    ...maintain(alert => alert.is_overdue),
    ...maintain(alert => !alert.is_overdue && !!alert.unconfirmed),
  ]
  if (imports.data) {
    tasks.push({
      key: 'imports',
      to: '/imports?view=review',
      title: t('dashboardPage.openImports', { count: imports.data }),
    })
  }
  if (lifts.data) {
    tasks.push({
      key: 'lifts',
      to: '/activities?lift_review=pending',
      title: t('dashboardPage.openLifts', { count: lifts.data }),
      detail: t('dashboardPage.openLiftsReason'),
    })
  }
  if (values.count) {
    tasks.push({
      key: 'values',
      to: '/activities?value_review=open',
      title: t('dashboardPage.openValues', { count: values.count }),
    })
  }
  tasks.push(...maintain(alert => !alert.is_overdue && !alert.unconfirmed))

  const sources = [
    { name: 'maintenance', query: maintenance },
    { name: 'imports', query: imports },
    { name: 'lifts', query: lifts },
    { name: 'values', query: values.query },
  ]
  return {
    tasks,
    /** There may be more alerts than these. */
    cut: alerts.length >= MOST_ALERTS,
    failed: failedSources(sources),
    pending: sources.some(({ query }) => query.isPending),
  }
}

export function OpenTasks({
  open: { tasks, cut, failed },
  rows,
  className,
}: {
  open: ReturnType<typeof useOpenTasks>
  /** How many are shown at first. */
  rows: number
  className?: string
}) {
  const { t } = useTranslation()
  const [all, setAll] = useState(false)

  return (
    <Section
      title={t('dashboardPage.open')}
      className={className}
      action={
        tasks.length > rows && (
          <button type="button" aria-expanded={all} onClick={() => setAll(!all)} className={ACTION_CLASS}>
            {all
              ? t('dashboardPage.fewer')
              : cut
                ? t('dashboardPage.all')
                : t('dashboardPage.allCount', { count: tasks.length })}
          </button>
        )
      }
    >
      <Rows>
        {(all ? tasks : tasks.slice(0, rows)).map(({ key, ...task }) => (
          <Row key={key} {...task} />
        ))}
        {all && cut && <Row to="/gear" title={t('dashboardPage.moreMaintenance')} />}
      </Rows>
      <SourceErrors sources={failed} />
    </Section>
  )
}
