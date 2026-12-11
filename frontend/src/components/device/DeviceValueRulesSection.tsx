import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { Trans, useTranslation } from 'react-i18next'
import {
  type DeviceValueRule,
  deleteDeviceValueRule,
  listDeviceValueRules,
  putDeviceValueRule,
  VALUE_METRICS,
  type ValueMetricName,
  type ValuePolicy,
} from '@/api/valueCheck'
import { linkButtonXs, noticeFrame, primaryButtonXs } from '@/components/activity/valueCheckStyles'
import {
  DeviceRuleApplyDialog,
  DeviceRuleApplyStatus,
  useDeviceRuleDialog,
} from '@/components/device/DeviceRuleApplyDialog'
import { Spinner } from '@/components/ui/Spinner'
import { useDeviceRuleApply } from '@/hooks/useActivityValueCheck'
import { metricKey } from '@/lib/valueCheckLabels'
import { deviceValueRulesQueryKey } from '@/lib/valueCheckQueryKeys'
import { useToast } from '@/lib/toast'
import { cn } from '@/lib/utils'

type PolicyChoice = ValuePolicy | 'none'

const POLICY_CHOICES: readonly PolicyChoice[] = ['none', 'strict', 'trust']

// aria-disabled controls keep the keyboard focus; they ignore input themselves.
const lockable = 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50'

interface DeviceValueRulesSectionProps {
  /** A recording device (`type === 'recorder'`); rules key on the recording device. */
  deviceId: string
}

interface RuleChange {
  metric: ValueMetricName
  choice: PolicyChoice
}

/**
 * Per-metric value rules of a recording device (none / strict / trust).
 * Picking a policy only stages it: "Speichern" stores it, so stepping
 * through the options with the arrow keys stores nothing. A stored rule
 * changes no activity by itself: the section offers to apply the rules to
 * the device's existing activities, and keeps that action available while
 * the device has a rule. Removing a rule is different: the server re-checks
 * the activities the rule had corrected at once, and the section says so. The action opens a dialog that runs
 * a dry run (its counts, total first) and applies on confirm.
 */
export function DeviceValueRulesSection({ deviceId }: DeviceValueRulesSectionProps) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const { addToast } = useToast()
  const apply = useDeviceRuleApply(deviceId)
  const dialog = useDeviceRuleDialog(apply)
  // After a change: what the user is told next. A stored rule changes nothing
  // until applied; a removed rule re-checks the activities it had corrected.
  const [offer, setOffer] = useState<'saved' | 'removed' | null>(null)
  // Staged policy per metric, until saved or set back to the stored one.
  const [drafts, setDrafts] = useState<Partial<Record<ValueMetricName, PolicyChoice>>>({})
  const selectRefs = useRef<Partial<Record<ValueMetricName, HTMLSelectElement | null>>>({})
  const saveRefs = useRef<Partial<Record<ValueMetricName, HTMLButtonElement | null>>>({})
  // Set at once on save: the mutation's pending state renders a tick later.
  const savingRef = useRef(false)

  const rules = useQuery({
    queryKey: deviceValueRulesQueryKey(deviceId),
    queryFn: () => listDeviceValueRules(deviceId),
  })

  const change = useMutation({
    mutationFn: async ({ metric, choice }: RuleChange): Promise<DeviceValueRule | null> => {
      if (choice === 'none') {
        await deleteDeviceValueRule(deviceId, metric)
        return null
      }
      return putDeviceValueRule(deviceId, metric, choice)
    },
    onSuccess: (stored, { metric, choice }) => {
      // Show the stored rule at once; the refetch in onSettled confirms it.
      qc.setQueryData<DeviceValueRule[]>(deviceValueRulesQueryKey(deviceId), old => [
        ...(old ?? []).filter(r => r.metric !== metric),
        ...(stored ? [stored] : []),
      ])
      // The save button goes away with the draft: keep the focus on the row.
      if (document.activeElement === saveRefs.current[metric]) selectRefs.current[metric]?.focus()
      setDrafts(d => {
        const next = { ...d }
        delete next[metric]
        return next
      })
      addToast({
        type: 'success',
        title: t(choice === 'none' ? 'valueCheck.deviceRule.deleted' : 'valueCheck.deviceRule.created'),
      })
      apply.reset()
      setOffer(choice === 'none' ? 'removed' : 'saved')
    },
    onError: () => {
      addToast({ type: 'error', title: t('valueCheck.deviceRule.saveFailed'), duration: 0 })
    },
    onSettled: () => {
      savingRef.current = false
      qc.invalidateQueries({ queryKey: deviceValueRulesQueryKey(deviceId) })
    },
  })

  // The device's activity list shows totals that the apply may change.
  const { phase } = apply
  useEffect(() => {
    if (phase === 'done') qc.invalidateQueries({ queryKey: ['device-activities', deviceId] })
  }, [phase, qc, deviceId])

  const openDialog = () => {
    setOffer(null)
    dialog.openAndStart()
  }

  const jobActive = phase === 'checking' || phase === 'applying'
  // Rules stay as they are while a check or apply runs on them.
  const selectsDisabled = !rules.isSuccess || jobActive
  const saving = change.isPending
  const offerShown = offer !== null && phase === 'idle'
  const removed = offer === 'removed'
  const hasRules = (rules.data?.length ?? 0) > 0
  const applyLocked = !rules.isSuccess || jobActive || saving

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
            const draft = drafts[metric] ?? current
            const dirty = draft !== current
            const savingThis = saving && change.variables?.metric === metric
            const selectId = `device-value-rule-${metric}`
            const save = () => {
              if (savingRef.current || !dirty) return
              savingRef.current = true
              change.mutate({ metric, choice: draft })
            }
            return (
              <div key={metric} className="grid gap-x-6 gap-y-1.5 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr]">
                <label htmlFor={selectId} className="pt-1.5 text-sm font-medium text-neutral-800 dark:text-neutral-200">
                  {t(metricKey(metric))}
                </label>
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <select
                      id={selectId}
                      ref={el => {
                        selectRefs.current[metric] = el
                      }}
                      value={draft}
                      disabled={selectsDisabled}
                      aria-disabled={saving || undefined}
                      onChange={e => {
                        if (saving) return
                        const choice = e.target.value as PolicyChoice
                        setDrafts(d => ({ ...d, [metric]: choice }))
                      }}
                      className={cn(
                        'block w-full max-w-xs cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-1.5 text-sm text-neutral-900 dark:text-neutral-100 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed',
                        lockable,
                      )}
                    >
                      {POLICY_CHOICES.map(choice => (
                        <option key={choice} value={choice}>
                          {t(`valueCheck.deviceRules.policy.${choice}`)}
                        </option>
                      ))}
                    </select>
                    {dirty && !selectsDisabled && (
                      <button
                        type="button"
                        ref={el => {
                          saveRefs.current[metric] = el
                        }}
                        className={cn(primaryButtonXs, lockable, 'inline-flex items-center gap-1.5')}
                        aria-disabled={saving || undefined}
                        onClick={save}
                      >
                        {savingThis && <Spinner className="h-3.5 w-3.5" />}
                        {t('common.save')}
                      </button>
                    )}
                  </div>
                  <p className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                    {t(`valueCheck.deviceRules.policyHelp.${draft}`)}
                  </p>
                  {rule?.firmware != null && (
                    <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                      <Trans
                        t={t}
                        i18nKey="valueCheck.deviceRules.firmware"
                        values={{ version: rule.firmware }}
                        components={{ version: <span className="font-mono" /> }}
                      />
                    </p>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}

      {(offerShown || hasRules) && (
        // One action, quiet while the rules are unchanged; framed as an offer
        // right after a change. The same button in both states keeps the focus.
        <div className={cn('mt-4', offerShown && cn(noticeFrame.neutral, 'px-3 py-2 text-sm'))}>
          {offerShown && (
            <p role="status" className="text-neutral-800 dark:text-neutral-200">
              {t(removed ? 'valueCheck.deviceRules.removedNote' : 'valueCheck.deviceRules.applyOffer')}
            </p>
          )}
          <div className={cn('flex flex-wrap items-center gap-x-3 gap-y-2', offerShown && 'mt-2')}>
            <button
              type="button"
              className={cn(offerShown && !removed ? primaryButtonXs : linkButtonXs, lockable)}
              aria-disabled={applyLocked || undefined}
              onClick={() => {
                if (!applyLocked) openDialog()
              }}
            >
              {t('valueCheck.deviceRules.applyOpen')}
            </button>
            {offerShown && (
              <button type="button" className={linkButtonXs} onClick={() => setOffer(null)}>
                {t(removed ? 'common.close' : 'valueCheck.deviceRule.dismiss')}
              </button>
            )}
          </div>
        </div>
      )}
      <DeviceRuleApplyStatus apply={apply} className="mt-4" />
      {dialog.open && <DeviceRuleApplyDialog apply={apply} onClose={dialog.close} />}
    </section>
  )
}
