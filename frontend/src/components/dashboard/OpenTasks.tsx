import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivities } from '@/api/activities'
import { fetchMaintenanceAlerts } from '@/api/gear'
import type { MaintenanceAlert } from '@/api/types'
import { useImportQueueCount } from '@/hooks/useImportQueueCount'
import { useOpenValueReviewCount } from '@/hooks/useOpenValueReviewCount'
import { useMaintenanceAlertText } from '@/lib/maintenanceAlertText'
import { Row, Rows } from './Row'
import { Section } from './Section'
import { failedSources, SourceErrors } from './SectionError'

const MAINTENANCE_ROWS = 3

/** Overdue, then what needs an answer, then what is due soon. */
function urgency(alert: MaintenanceAlert): number {
  if (alert.is_overdue) return 0
  return alert.unconfirmed ? 1 : 2
}

/** What waits for the user, or nothing. */
export function OpenTasks() {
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

  const alerts = [...(maintenance.data ?? [])].sort((a, b) => urgency(a) - urgency(b))
  const failed = failedSources([
    { name: 'maintenance', query: maintenance },
    { name: 'imports', query: imports },
    { name: 'lifts', query: lifts },
    { name: 'values', query: values.query },
  ])
  if (!alerts.length && !imports.data && !lifts.data && !values.count && !failed.length) return null

  return (
    <Section title={t('dashboardPage.open')}>
      <Rows>
        {alerts.slice(0, MAINTENANCE_ROWS).map(alert => {
          const { subject, name, progress, state, href } = alertText(alert)
          const gear = alert.component_id && alert.gear_id ? alert.gear_name : ''
          return (
            <Row
              key={alert.interval_id}
              to={href}
              title={`${subject}: ${name}`}
              detail={[gear, progress].filter(Boolean).join(', ')}
              value={state}
            />
          )
        })}
        {alerts.length > MAINTENANCE_ROWS && <Row to="/gear" title={t('dashboardPage.moreMaintenance')} />}
        {!!imports.data && (
          <Row to="/imports?view=review" title={t('dashboardPage.openImports', { count: imports.data })} />
        )}
        {!!lifts.data && (
          <Row
            to="/activities?lift_review=pending"
            title={t('dashboardPage.openLifts', { count: lifts.data })}
            detail={t('dashboardPage.openLiftsReason')}
          />
        )}
        {!!values.count && (
          <Row to="/activities?value_review=open" title={t('dashboardPage.openValues', { count: values.count })} />
        )}
      </Rows>
      <SourceErrors sources={failed} />
    </Section>
  )
}
