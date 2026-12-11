import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Cpu } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { listDeviceValueRules, putDeviceValueRule, type ValueMetricName, type ValuePolicy } from '@/api/valueCheck'
import { linkButtonXs, primaryButtonXs } from '@/components/activity/valueCheckStyles'
import {
  DeviceRuleApplyDialog,
  DeviceRuleApplyStatus,
  useDeviceRuleDialog,
} from '@/components/device/DeviceRuleApplyDialog'
import { Spinner } from '@/components/ui/Spinner'
import { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { useToast } from '@/lib/toast'
import { deviceValueRulesQueryKey } from '@/lib/valueCheckQueryKeys'
import { cn } from '@/lib/utils'

interface DeviceRuleOfferProps {
  /** The recording device (`activity.recording_device_id`). */
  deviceId: string
  metric: ValueMetricName
  /** From `offeredDevicePolicy` (`lib/valueCheckFormat.ts`). */
  policy: ValuePolicy
  /** Hides the offer (the caller keeps it hidden for this activity and metric). */
  onDismiss: () => void
}

/**
 * The strict offer per metric. A strict rule corrects the elevation and the
 * moving time only when a second source backs the recording, so their offer
 * names that condition.
 */
const STRICT_OFFER = {
  distance: 'valueCheck.deviceRule.offerStrict',
  elevation: 'valueCheck.deviceRule.offerStrictElevation',
  moving_time: 'valueCheck.deviceRule.offerStrictMovingTime',
} as const satisfies Record<ValueMetricName, string>

/**
 * Offers a device value rule after a user decision: create the rule, then
 * apply it to the device's existing activities in a dialog (dry-run counts
 * first, then confirm). Renders nothing while the rules load or when
 * the device already has a rule of this policy for the metric; says so when
 * accepting replaces the device's other rule for the metric.
 */
export function DeviceRuleOffer({ deviceId, metric, policy, onDismiss }: DeviceRuleOfferProps) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const [created, setCreated] = useState(false)
  const apply = useDeviceRuleApply(deviceId)
  const dialog = useDeviceRuleDialog(apply)
  // The dialog's trigger (Accept) is gone once the rule is saved, so the
  // dialog cannot hand the focus back: when it closes into the status line
  // (applying, done, failed), that line takes the focus.
  const statusRef = useRef<HTMLDivElement>(null)
  const wasOpen = useRef(false)
  useEffect(() => {
    if (wasOpen.current && !dialog.open) {
      const active = document.activeElement
      if (!active || active === document.body) statusRef.current?.focus()
    }
    wasOpen.current = dialog.open
  }, [dialog.open])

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
      // Accepting is the explicit request to apply: the dialog runs the dry run.
      dialog.openAndStart()
    },
    onError: () => {
      addToast({ type: 'error', title: t('valueCheck.deviceRule.saveFailed'), duration: 0 })
    },
  })

  // The device's current rule for the metric, if any: accepting replaces it.
  let replaced: ValuePolicy | null = null
  if (!created) {
    if (!rules.isSuccess) return null
    const current = rules.data.find(r => r.metric === metric)
    if (current?.policy === policy) return null
    replaced = current?.policy ?? null
  }

  if (created) {
    const close = () => {
      if (dialog.close()) onDismiss()
    }
    return (
      <>
        <div ref={statusRef} tabIndex={-1} className="focus:outline-none">
          <DeviceRuleApplyStatus apply={apply} onClose={close} />
        </div>
        {dialog.open && <DeviceRuleApplyDialog apply={apply} onClose={close} />}
      </>
    )
  }

  const offer = t(policy === 'strict' ? STRICT_OFFER[metric] : 'valueCheck.deviceRule.offerTrust')
  return (
    // A quiet line inside the metric group, no frame: the group already is the card.
    <div className="flex items-start gap-2 px-2 pt-1 text-sm">
      <Cpu className="mt-0.5 h-4 w-4 shrink-0 text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
      <div className="min-w-0 flex-1">
        <p className="text-neutral-800 dark:text-neutral-200">{offer}</p>
        {replaced && (
          <p className="mt-0.5 text-neutral-600 dark:text-neutral-400">
            {t('valueCheck.deviceRule.replacesRule', { current: t(`valueCheck.deviceRules.policy.${replaced}`) })}
          </p>
        )}
        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">
          <button
            type="button"
            className={cn(primaryButtonXs, 'inline-flex items-center gap-1.5')}
            disabled={save.isPending}
            onClick={() => save.mutate()}
          >
            {save.isPending && <Spinner className="h-3.5 w-3.5" />}
            {t('valueCheck.deviceRule.accept')}
          </button>
          <button type="button" className={linkButtonXs} disabled={save.isPending} onClick={onDismiss}>
            {t('valueCheck.deviceRule.dismiss')}
          </button>
        </div>
      </div>
    </div>
  )
}
