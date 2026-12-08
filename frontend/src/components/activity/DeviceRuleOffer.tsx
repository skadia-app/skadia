import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Cpu, X } from 'lucide-react'
import { type ReactNode, useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  listDeviceValueRules,
  putDeviceValueRule,
  type ValueMetricCounts,
  type ValueMetricName,
  type ValuePolicy,
} from '@/api/valueCheck'
import { Spinner } from '@/components/ui/Spinner'
import { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { useToast } from '@/lib/toast'

export const deviceValueRulesQueryKey = (deviceId: string) => ['device-value-rules', deviceId] as const

interface DeviceRuleOfferProps {
  /** The recording device (`activity.recording_device_id`). */
  deviceId: string
  metric: ValueMetricName
  /** From `offeredDevicePolicy` (`lib/valueCheckFormat.ts`). */
  policy: ValuePolicy
  /** Activity whose value check is refreshed after applying the rule. */
  activityId: string
  /** Hides the offer (the caller keeps it hidden for this activity and metric). */
  onDismiss: () => void
}

const COUNT_KEYS: { field: keyof ValueMetricCounts; key: string }[] = [
  { field: 'device_rule', key: 'deviceRule' },
  { field: 'auto', key: 'auto' },
  { field: 'hints', key: 'hints' },
  { field: 'removals', key: 'removals' },
]

const btnPrimary =
  'cursor-pointer rounded-md bg-sky-600 px-2.5 py-1 text-xs font-medium text-white transition-colors hover:bg-sky-700 disabled:cursor-not-allowed disabled:opacity-60'
const btnSecondary =
  'cursor-pointer rounded-md px-2.5 py-1 text-xs font-medium text-neutral-600 transition-colors hover:bg-neutral-100 hover:text-neutral-900 dark:text-neutral-300 dark:hover:bg-neutral-800 dark:hover:text-neutral-100'

/**
 * Offers a device value rule after a user decision: create the rule, then
 * apply it to the device's existing activities (dry-run counts first, one
 * line per kind, then confirm). Renders nothing while the rules load or when
 * the device already has a rule of this policy for the metric.
 */
export function DeviceRuleOffer({ deviceId, metric, policy, activityId, onDismiss }: DeviceRuleOfferProps) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const [created, setCreated] = useState(false)
  const apply = useDeviceRuleApply(deviceId, activityId)

  const rules = useQuery({
    queryKey: deviceValueRulesQueryKey(deviceId),
    queryFn: () => listDeviceValueRules(deviceId),
    enabled: !created,
  })

  const save = useMutation({
    mutationFn: () => putDeviceValueRule(deviceId, metric, policy),
    onSuccess: () => {
      setCreated(true)
      qc.invalidateQueries({ queryKey: deviceValueRulesQueryKey(deviceId) })
      addToast({ type: 'success', title: t('valueCheck.deviceRule.created') })
      void apply.start()
    },
    onError: () => {
      addToast({ type: 'error', title: t('valueCheck.deviceRule.saveFailed'), duration: 0 })
    },
  })

  if (!created) {
    if (!rules.isSuccess) return null
    if (rules.data.some(r => r.metric === metric && r.policy === policy)) return null
  }

  const counts = apply.counts
  const countLines = counts ? COUNT_KEYS.filter(c => counts[c.field] > 0) : []

  let body: ReactNode
  let actions: ReactNode = null
  let closable = true
  if (!created) {
    body = t(policy === 'strict' ? 'valueCheck.deviceRule.offerStrict' : 'valueCheck.deviceRule.offerTrust')
    closable = false
    actions = (
      <>
        <button type="button" className={btnPrimary} disabled={save.isPending} onClick={() => save.mutate()}>
          {t('valueCheck.deviceRule.accept')}
        </button>
        <button type="button" className={btnSecondary} onClick={onDismiss}>
          {t('valueCheck.deviceRule.dismiss')}
        </button>
      </>
    )
  } else {
    switch (apply.phase) {
      case 'idle':
      case 'checking':
      case 'applying':
        body = (
          <span className="inline-flex items-center gap-2">
            <Spinner className="h-3.5 w-3.5" />
            {t('valueCheck.deviceRule.applyRunning')}
          </span>
        )
        closable = apply.phase === 'idle'
        break
      case 'preview':
        body = (
          <div>
            <div className="font-medium">{t('valueCheck.deviceRule.applyTitle')}</div>
            {countLines.length > 0 ? (
              <ul className="mt-1 space-y-0.5">
                {countLines.map(c => (
                  <li key={c.field}>{t(`valueCheck.deviceRule.count.${c.key}`, { count: counts?.[c.field] ?? 0 })}</li>
                ))}
              </ul>
            ) : (
              <p className="mt-1">{t('valueCheck.deviceRule.noChanges')}</p>
            )}
          </div>
        )
        if (countLines.length > 0) {
          closable = false
          actions = (
            <>
              <button type="button" className={btnPrimary} onClick={() => void apply.confirm()}>
                {t('valueCheck.deviceRule.applyConfirm')}
              </button>
              <button type="button" className={btnSecondary} onClick={onDismiss}>
                {t('valueCheck.deviceRule.dismiss')}
              </button>
            </>
          )
        }
        break
      case 'done':
        body = t('valueCheck.deviceRule.applyDone')
        break
      case 'none':
        body = t('valueCheck.deviceRule.noActivities')
        break
      case 'busy':
        body = t('valueCheck.deviceRule.applyBusy')
        break
      case 'failed':
        body = t('valueCheck.deviceRule.applyFailed')
        break
    }
  }

  return (
    <div className="flex items-start gap-2.5 rounded-md border border-sky-200 bg-sky-50/60 px-3 py-2 text-sm text-neutral-800 dark:border-sky-900 dark:bg-sky-950/30 dark:text-neutral-200">
      <Cpu className="mt-0.5 h-4 w-4 shrink-0 text-sky-600 dark:text-sky-400" aria-hidden="true" />
      <div className="min-w-0 flex-1">
        <div>{body}</div>
        {actions && <div className="mt-2 flex flex-wrap gap-2">{actions}</div>}
      </div>
      {closable && (
        <button
          type="button"
          className="cursor-pointer rounded p-0.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200"
          aria-label={t('valueCheck.deviceRule.close')}
          title={t('valueCheck.deviceRule.close')}
          onClick={onDismiss}
        >
          <X className="h-4 w-4" />
        </button>
      )}
    </div>
  )
}
