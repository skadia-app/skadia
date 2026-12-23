import { Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { WorkshopTakeoverItem, WorkshopTakeoverState } from '@/api/workshop'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { partDate } from './dates'

const reasons = new Set(['balance_loss', 'invalid_identity', 'unresolved_assignment', 'cost_overflow', 'source_totals'])

/** Causes with their own plain explanation; other codes get a general one. */
const itemCauses = new Set([
  'balance_loss',
  'invalid_identity',
  'unresolved_assignment',
  'invalidParent',
  'fillRequiresAssembly',
  'initialFillRequired',
])

/**
 * Tells why the equipment still uses its earlier data when the automatic
 * switch to the dated workshop history waits for something, and names the
 * affected entries with a link to the equipment where they can be changed.
 * Renders nothing while the switch is merely being checked or needs nothing
 * from the user.
 */
export function WorkshopTakeoverNotice({ takeover }: { takeover?: WorkshopTakeoverState }) {
  const { t, i18n } = useTranslation()
  if (!takeover) return null
  let title = t('workshop.takeoverNotice.title')
  let message: string
  let action: string
  let items: WorkshopTakeoverItem[] = []
  switch (takeover.state) {
    case 'unbalanced': {
      const reason = takeover.reason && reasons.has(takeover.reason) ? takeover.reason : 'other'
      const metric = takeover.metric ? usageMetricLabels[takeover.metric as keyof typeof usageMetricLabels] : undefined
      message = t(`workshop.takeoverNotice.unbalanced.${reason}`)
      if (metric) message = `${message} ${t('workshop.takeoverNotice.metric', { metric: t(metric) })}`
      action = t('workshop.takeoverNotice.unbalanced.action')
      items = takeover.items ?? []
      break
    }
    case 'blocked':
      message = t('workshop.takeoverNotice.blocked.message')
      action = t('workshop.takeoverNotice.blocked.action')
      items = takeover.items ?? []
      break
    case 'retrying': {
      const next = takeover.nextAttemptAt ? new Date(takeover.nextAttemptAt) : undefined
      message = t('workshop.takeoverNotice.retrying.message')
      action =
        next && !Number.isNaN(next.getTime())
          ? t('workshop.takeoverNotice.retrying.at', { time: partDate(next, takeover.zone, i18n.language, true) })
          : t('workshop.takeoverNotice.retrying.later')
      break
    }
    case 'failed':
      title = t('workshop.takeoverNotice.failed.title')
      message = t(`workshop.takeoverNotice.failed.${takeover.reason === 'exhausted' ? 'exhausted' : 'permanent'}`)
      action = t('workshop.takeoverNotice.failed.action')
      break
    default:
      return null
  }
  // Named entries explain the cause one by one; the general sentences would only repeat it.
  const named = items.length > 0
  return (
    <div
      role="status"
      className="flex items-start gap-2 rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-sm text-neutral-700 dark:border-neutral-700 dark:bg-neutral-800/50 dark:text-neutral-300"
    >
      <Info className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
      <div className="min-w-0 space-y-1">
        <p className="font-medium text-neutral-900 dark:text-neutral-100">{title}</p>
        {!named && <p>{message}</p>}
        {items.length > 0 && (
          <ul className="space-y-1" aria-label={t('workshop.takeoverNotice.items')}>
            {items.map(item => (
              <TakeoverItem
                key={`${item.target.kind}:${item.target.id}:${item.code}:${item.metric ?? ''}`}
                item={item}
              />
            ))}
          </ul>
        )}
        <p>{named ? t('workshop.takeoverNotice.fixItems') : action}</p>
      </div>
    </div>
  )
}

function TakeoverItem({ item }: { item: WorkshopTakeoverItem }) {
  const { t } = useTranslation()
  const isGear = item.target.kind === 'gear'
  const name = item.name || t(isGear ? 'workshop.takeoverNotice.unnamedGear' : 'workshop.takeoverNotice.unnamedPart')
  const metric = item.metric ? usageMetricLabels[item.metric as keyof typeof usageMetricLabels] : undefined
  const cause = itemCauses.has(item.code)
    ? t(`workshop.takeoverNotice.cause.${item.code}`, { metric: metric ? t(metric) : '' })
    : t('workshop.takeoverNotice.cause.other')
  // A name is only known for an entry that still exists; a deleted one gets no link.
  const gearId = isGear ? (item.name ? item.target.id : undefined) : item.gearId
  const gearName = isGear ? item.name : item.gearName
  return (
    <li className="wrap-anywhere">
      <span className="font-medium text-neutral-900 dark:text-neutral-100">{name}</span>
      {!isGear && gearName && <span>{` · ${t('workshop.takeoverNotice.atGear', { gear: gearName })}`}</span>}
      <span>{`: ${cause}`}</span>
      {gearId ? (
        <>
          {' '}
          <Link className="text-accent-DEFAULT hover:underline" to={`/gear/${gearId}`}>
            {t('workshop.takeoverNotice.openGear', { gear: gearName || name })}
          </Link>
        </>
      ) : (
        !isGear &&
        item.name && (
          <>
            {' '}
            <Link className="text-accent-DEFAULT hover:underline" to="/gear">
              {t('workshop.takeoverNotice.openStock')}
            </Link>
          </>
        )
      )}
    </li>
  )
}
