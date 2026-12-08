import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  deleteDeviceValueRule,
  listDeviceValueRules,
  putDeviceValueRule,
  VALUE_METRICS,
  type ValueMetricName,
  type ValuePolicy,
} from '@/api/valueCheck'
import { deviceValueRulesQueryKey } from '@/components/activity/DeviceRuleOffer'
import { linkButtonXs, noticeFrame, primaryButtonXs } from '@/components/activity/valueCheckStyles'
import {
  DeviceRuleApplyDialog,
  DeviceRuleApplyStatus,
  deviceRuleDialogPhase,
} from '@/components/device/DeviceRuleApplyDialog'
import { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { metricKey } from '@/lib/valueCheckLabels'
import { useToast } from '@/lib/toast'
import { cn } from '@/lib/utils'

type PolicyChoice = ValuePolicy | 'none'

const POLICY_CHOICES: readonly PolicyChoice[] = ['none', 'strict', 'trust']

interface DeviceValueRulesSectionProps {
  /** A recording device (`type === 'recorder'`); rules key on the recording device. */
  deviceId: string
}

/**
 * Per-metric value rules of a recording device (none / strict / trust).
 * A stored or removed rule changes no activity by itself: every change offers
 * to apply the rules to the device's existing activities. The offer opens a
 * dialog that runs a dry run (one count line per kind) and applies on
 * confirm. The dialog opens only on that explicit click, never from the
 * select, so changing a rule with the keyboard starts no job.
 */
export function DeviceValueRulesSection({ deviceId }: DeviceValueRulesSectionProps) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const apply = useDeviceRuleApply(deviceId)
  // After a change: the offer to apply the rules, then the dialog.
  const [offerOpen, setOfferOpen] = useState(false)
  const [dialogOpen, setDialogOpen] = useState(false)

  const rules = useQuery({
    queryKey: deviceValueRulesQueryKey(deviceId),
    queryFn: () => listDeviceValueRules(deviceId),
  })

  const change = useMutation({
    mutationFn: async ({ metric, choice }: { metric: ValueMetricName; choice: PolicyChoice }) => {
      if (choice === 'none') {
        await deleteDeviceValueRule(deviceId, metric)
      } else {
        await putDeviceValueRule(deviceId, metric, choice)
      }
      return choice
    },
    onSuccess: choice => {
      addToast({
        type: 'success',
        title: t(choice === 'none' ? 'valueCheck.deviceRule.deleted' : 'valueCheck.deviceRule.created'),
      })
      // A changed or removed rule changes nothing until applied (stale check).
      apply.reset()
      setOfferOpen(true)
    },
    onError: () => {
      addToast({ type: 'error', title: t('valueCheck.deviceRule.saveFailed'), duration: 0 })
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: deviceValueRulesQueryKey(deviceId) })
    },
  })

  // The device's activity list shows totals that the apply may change.
  const { phase } = apply
  useEffect(() => {
    if (phase === 'done') qc.invalidateQueries({ queryKey: ['device-activities', deviceId] })
    // The dialog covers the dry run only; the outcome shows in the section.
    if (!deviceRuleDialogPhase(phase)) setDialogOpen(false)
  }, [phase, qc, deviceId])

  const openDialog = () => {
    setOfferOpen(false)
    setDialogOpen(true)
    void apply.start()
  }
  const closeDialog = () => {
    setDialogOpen(false)
    apply.reset()
  }

  const jobActive = phase === 'checking' || phase === 'applying'
  const disabled = !rules.isSuccess || change.isPending || jobActive

  return (
    <section
      className="rounded-xl border border-neutral-200 p-5 dark:border-neutral-800"
      aria-labelledby="device-value-rules-title"
    >
      <h2
        id="device-value-rules-title"
        className="text-sm font-medium uppercase tracking-wider text-neutral-500 dark:text-neutral-400"
      >
        {t('valueCheck.deviceRules.title')}
      </h2>
      <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t('valueCheck.deviceRules.description')}</p>

      {rules.isError ? (
        <p className={cn(noticeFrame.error, 'mt-4 px-3 py-2 text-sm text-red-700 dark:text-red-300')}>
          {t('valueCheck.deviceRules.loadFailed')}
        </p>
      ) : (
        <div className="mt-4 divide-y divide-neutral-100 dark:divide-neutral-800">
          {VALUE_METRICS.map(metric => {
            const rule = rules.data?.find(r => r.metric === metric)
            const current: PolicyChoice = rule?.policy ?? 'none'
            const selectId = `device-value-rule-${metric}`
            return (
              <div key={metric} className="grid gap-x-6 gap-y-1.5 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr]">
                <label htmlFor={selectId} className="pt-1.5 text-sm font-medium text-neutral-800 dark:text-neutral-200">
                  {t(metricKey(metric))}
                </label>
                <div className="min-w-0">
                  <select
                    id={selectId}
                    value={current}
                    disabled={disabled}
                    onChange={e => {
                      const choice = e.target.value as PolicyChoice
                      if (choice === current) return
                      change.mutate({ metric, choice })
                    }}
                    className="block w-full max-w-xs cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
                  >
                    {POLICY_CHOICES.map(choice => (
                      <option key={choice} value={choice}>
                        {t(`valueCheck.deviceRules.policy.${choice}`)}
                      </option>
                    ))}
                  </select>
                  <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                    {t(`valueCheck.deviceRules.policyHelp.${current}`)}
                  </p>
                  {rule?.firmware != null && (
                    <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                      {t('valueCheck.deviceRules.firmware')}: <span className="font-mono">{rule.firmware}</span>
                    </p>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}

      {offerOpen && phase === 'idle' && (
        <div role="status" className={cn(noticeFrame.neutral, 'mt-4 px-3 py-2 text-sm')}>
          <p className="text-neutral-800 dark:text-neutral-200">{t('valueCheck.deviceRules.applyOffer')}</p>
          <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">
            <button type="button" className={primaryButtonXs} disabled={disabled} onClick={openDialog}>
              {t('valueCheck.deviceRules.applyOpen')}
            </button>
            <button type="button" className={linkButtonXs} onClick={() => setOfferOpen(false)}>
              {t('valueCheck.deviceRule.dismiss')}
            </button>
          </div>
        </div>
      )}
      <DeviceRuleApplyStatus apply={apply} className="mt-4" />
      {dialogOpen && deviceRuleDialogPhase(phase) && <DeviceRuleApplyDialog apply={apply} onClose={closeDialog} />}
    </section>
  )
}
