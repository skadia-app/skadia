import { useTranslation } from 'react-i18next'
import type { MaintenanceAlert } from '@/api/types'
import { formatLocalDay } from '@/components/gear/workshop/dates'
import { measurementNumber, measurementText } from '@/components/gear/workshop/maintenance/conditionText'
import { workshopNoticeHref, workshopTargetHref } from '@/components/gear/workshop/workshopLinks'
import { careName } from '@/lib/careNames'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { displayServiceIntervalName } from '@/lib/i18nDisplay'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export interface MaintenanceAlertText {
  /** The part, or the equipment when the work is on the equipment itself. */
  subject: string
  /** The work that is due. */
  name: string
  /** Use so far and limit, or the day of a deadline. Empty when the day is unknown. */
  progress: string
  /** Overdue and by how much, to be clarified, due soon or the share of the limit. */
  state: string
  href: string
}

/** Puts a maintenance alert into words for every view that shows one. */
export function useMaintenanceAlertText(): (alert: MaintenanceAlert) => MaintenanceAlertText {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()

  return alert => {
    const amount = (value: number) =>
      alert.unit === undefined
        ? formatUsageMetric(alert.interval_type, value, units)
        : measurementText(value, alert.unit, measurementNumber(units.options.locale), t)
    const deadline = alert.interval_type === 'deadline'

    function state() {
      const overdueBy = alert.current_value - alert.threshold_value
      if (alert.is_overdue) {
        if (alert.unit !== undefined) return t('workshop.care.states.wearLimit')
        if (overdueBy <= 0) return t('activityOperations.maintenance.due')
        return t('activityOperations.maintenance.overdueBy', { amount: amount(overdueBy) })
      }
      if (alert.unconfirmed) return t('activityOperations.maintenance.clarify')
      if (deadline) return t('activityOperations.maintenance.dueSoon')
      return `${alert.threshold_value > 0 ? Math.round((alert.current_value / alert.threshold_value) * 100) : 0}%`
    }

    function progress() {
      if (!deadline) return `${amount(alert.current_value)} / ${amount(alert.threshold_value)}`
      return (alert.due_on && formatLocalDay(alert.due_on, units.options.locale)) ?? ''
    }

    return {
      subject: alert.component_id ? alert.component_name : alert.gear_name,
      name: alert.interval_key
        ? careName({ key: alert.interval_key, name: alert.interval_name }, t, i18n.language)
        : displayServiceIntervalName(alert.interval_name, t),
      progress: progress(),
      state: state(),
      href: alertHref(alert),
    }
  }
}

/** The part an alert is about; work on the equipment itself is found in its maintenance plan. */
function alertHref(alert: MaintenanceAlert) {
  if (!alert.gear_id) return workshopTargetHref({ kind: 'part', id: alert.component_id })
  if (alert.component_id) return `/gear/${alert.gear_id}?tab=components&component=${alert.component_id}`
  return workshopNoticeHref({
    kind: alert.unit === undefined ? 'task' : 'measurement',
    id: alert.interval_id,
    gearId: alert.gear_id,
  })
}
