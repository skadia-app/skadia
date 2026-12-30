import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { waiveLLMEval, type LLMSystemConfig } from '@/api/llmSettings'
import Toggle from '@/components/Toggle'
import { failedCasesFromReport, type LLMOperations } from '../LLMEvaluation'
import { ROLE_ORDER, type Draft } from './llmConfigForm'
import { assessmentWriteError, type SaveFeedback } from './llmFeedback'

const MANAGED_ROLE_KEYS = new Set(ROLE_ORDER)
const EVAL_STATUS_KEYS = new Set(['passed', 'waived', 'failed', 'untested', 'unknown'])

function getRoleLabel(role: string, t: TFunction): string {
  if (MANAGED_ROLE_KEYS.has(role)) return t(`llmSettings.roles.${role}.label`)
  return t('llmSettings.roles.custom.label', { role })
}

function getRoleDescription(role: string, t: TFunction): string {
  if (MANAGED_ROLE_KEYS.has(role)) return t(`llmSettings.roles.${role}.description`)
  return t('llmSettings.roles.custom.description')
}

function evalStatusLabel(status: LLMSystemConfig['eval_status'] | string | undefined, t: TFunction): string {
  const key = status && EVAL_STATUS_KEYS.has(status) ? status : 'unknown'
  return t(`llmSettings.evalStatus.${key}`)
}

const EVAL_STATUS_CLASSES = new Map([
  ['passed', 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300'],
  ['waived', 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'],
  ['failed', 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300'],
])

function RoleSummary({
  role,
  label,
  outcome,
  t,
}: {
  role: LLMSystemConfig
  label: string
  outcome?: SaveFeedback
  t: TFunction
}) {
  const failedCases = failedCasesFromReport(role.eval_report)
  const statusClasses =
    EVAL_STATUS_CLASSES.get(role.eval_status) ??
    'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300'
  return (
    <div className="min-w-0 wrap-anywhere">
      <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{label}</h3>
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{getRoleDescription(role.role, t)}</p>
      <span className={`mt-1 inline-block rounded px-2 py-0.5 text-xs ${statusClasses}`}>
        {t('llmSettings.statusWithValue', { status: evalStatusLabel(role.eval_status, t) })}
      </span>
      {outcome &&
        (!outcome.saved ? (
          <p role="alert" className="text-xs text-rose-600">
            {t('llmSettings.saveFailed', { error: outcome.error })}
          </p>
        ) : outcome.warning ? (
          <p role="status" className="text-xs text-amber-700 dark:text-amber-300">
            {t('llmSettings.saveWarning', { warning: outcome.warning })}
          </p>
        ) : (
          <p className="text-xs text-green-700 dark:text-green-300">{t('llmSettings.run.saved')}</p>
        ))}
      {role.eval_report?.reasoning_effort_omitted === true && <p className="text-xs">{t('llmSettings.run.omitted')}</p>}
      {failedCases.length > 0 && (role.eval_status === 'failed' || role.eval_status === 'waived') && (
        <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">
          {t('llmSettings.eval.failedCasesList', { cases: failedCases.join(', ') })}
        </p>
      )}
    </div>
  )
}

export default function LLMRoleControls({
  roles,
  shared,
  enabledByRole,
  feedback,
  operations,
  isDirty,
  setLocalSaveError,
  onToggleRole,
}: {
  roles: LLMSystemConfig[]
  shared: boolean
  enabledByRole: Draft['enabledByRole']
  feedback: Record<string, SaveFeedback>
  operations: LLMOperations
  isDirty: boolean
  setLocalSaveError: (message: string | null) => void
  onToggleRole: (role: string, checked: boolean) => void
}) {
  const { t } = useTranslation()
  const [waiverReasons, setWaiverReasons] = useState<Record<string, { text: string; revision: string }>>({})
  const [waivingRole, setWaivingRole] = useState<string | null>(null)

  const saveWaiver = (roleName: string) => {
    const draftReason = waiverReasons[roleName]
    const reason = draftReason?.text.trim()
    if (isDirty || !reason) return
    void operations.perform(async () => {
      setWaivingRole(roleName)
      setLocalSaveError(null)
      try {
        await waiveLLMEval(roleName, reason, draftReason.revision)
        setWaiverReasons(current => {
          const next = { ...current }
          delete next[roleName]
          return next
        })
      } catch (err) {
        setLocalSaveError(assessmentWriteError(err, t))
      } finally {
        setWaivingRole(null)
      }
    })
  }

  const waiverDisabledReason = isDirty ? t('llmSettings.eval.saveBeforeWaiver') : null
  return (
    <div className={shared ? 'grid gap-3 md:grid-cols-2' : ''}>
      {roles.map(role => {
        const label = getRoleLabel(role.role, t)
        const outcome = feedback[role.role]
        const reason = waiverReasons[role.role]
        return (
          <div
            key={role.role}
            className={
              shared ? 'rounded-lg border border-neutral-100 dark:border-neutral-800 px-3 py-2 space-y-2' : 'space-y-2'
            }
          >
            <div className="flex items-start justify-between gap-3">
              <RoleSummary role={role} label={label} outcome={outcome} t={t} />
              <Toggle
                checked={!!enabledByRole[role.role]}
                onChange={checked => onToggleRole(role.role, checked)}
                aria-label={t('llmSettings.enableRole', { role: label })}
              />
            </div>
            {enabledByRole[role.role] && role.eval_status === 'failed' && (
              <div className="flex gap-2">
                <input
                  type="text"
                  value={reason?.text ?? ''}
                  onChange={e =>
                    setWaiverReasons(current => ({
                      ...current,
                      [role.role]: { text: e.target.value, revision: reason?.text ? reason.revision : role.revision },
                    }))
                  }
                  placeholder={t('llmSettings.waiver.reasonPlaceholder')}
                  className="min-w-0 flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 px-2 py-1 text-xs text-neutral-900 dark:text-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
                  aria-label={
                    shared
                      ? t('llmSettings.waiver.reasonAriaLabel', { role: label })
                      : t('llmSettings.waiver.reasonLabel')
                  }
                />
                <button
                  type="button"
                  onClick={() => saveWaiver(role.role)}
                  disabled={
                    !!waiverDisabledReason ||
                    waivingRole === role.role ||
                    !reason?.text.trim() ||
                    role.revision == null ||
                    reason.revision !== role.revision
                  }
                  title={waiverDisabledReason ?? undefined}
                  className="cursor-pointer px-2 py-1 rounded-lg text-xs border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors whitespace-nowrap"
                >
                  {waivingRole === role.role ? t('common.saving') : t('llmSettings.waiver.submit')}
                </button>
              </div>
            )}
            {reason?.text && reason.revision !== role.revision && (
              <p className="text-xs text-amber-700 dark:text-amber-300">
                {t('llmSettings.run.config_changed')}{' '}
                <button
                  type="button"
                  className="text-accent-DEFAULT hover:underline cursor-pointer"
                  onClick={() =>
                    setWaiverReasons(current => ({ ...current, [role.role]: { text: '', revision: role.revision } }))
                  }
                >
                  {t('common.cancel')}
                </button>
              </p>
            )}
            {enabledByRole[role.role] && role.eval_status === 'failed' && waiverDisabledReason && (
              <p className="text-xs text-amber-600 dark:text-amber-400">{waiverDisabledReason}</p>
            )}
          </div>
        )
      })}
    </div>
  )
}
