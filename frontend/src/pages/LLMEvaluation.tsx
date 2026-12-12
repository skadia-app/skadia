import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { type LLMEvalProgress, type LLMEvalResult, type LLMSystemConfig, runLLMEval } from '@/api/llmSettings'
import { ApiError } from '@/api/client'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { authSession } from '@/lib/authSession'

interface Selection {
  roles: LLMSystemConfig[]
  model?: string
}

type Row = {
  role: string
  model?: string
  status: 'queued' | 'running' | 'skipped' | LLMEvalResult['status']
  progress?: LLMEvalProgress
  report?: LLMEvalResult
}

const secondary =
  'cursor-pointer px-3 py-1.5 rounded-lg text-sm border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50'

function interrupted(code: string, retry?: number): LLMEvalResult {
  return { status: 'interrupted', completed: false, code, retry_after_s: retry }
}

function failure(error: unknown): LLMEvalResult {
  if (error instanceof ApiError && typeof error.json?.code === 'string') {
    const seconds = error.json.retry_after_s
    return interrupted(
      error.json.code,
      typeof seconds === 'number' && Number.isSafeInteger(seconds) && seconds > 0 ? seconds : undefined,
    )
  }
  return interrupted('unknown')
}

// Both settings views and the alternative model picker share one in-flight
// operation. A cancelled request can still settle after a new run has started.
export function useLLMOperations(refresh: () => Promise<void>) {
  const active = useRef<AbortController | null>(null)
  const [busy, setBusy] = useState(false)
  const [selection, setSelection] = useState<Selection | null>(null)
  const [rows, setRows] = useState<Row[]>([])
  const [running, setRunning] = useState(false)

  useEffect(
    () => () => {
      if (!active.current) return
      active.current.abort()
      active.current = null
      void refresh()
    },
    [],
  )

  async function finish(operation: AbortController) {
    try {
      await refresh()
    } finally {
      if (active.current === operation) {
        active.current = null
        setBusy(false)
      }
    }
  }

  async function perform(action: (signal: AbortSignal) => Promise<void>) {
    if (active.current) return
    const operation = new AbortController()
    active.current = operation
    setBusy(true)
    try {
      await action(operation.signal)
    } finally {
      if (active.current === operation && !operation.signal.aborted) await finish(operation)
    }
  }

  function cancel() {
    if (!running || !active.current) return
    active.current.abort()
    void finish(active.current)
    setRunning(false)
    setRows(current =>
      current.map(row =>
        row.status === 'queued'
          ? { ...row, status: 'skipped' }
          : row.status === 'running'
            ? { ...row, status: 'interrupted', report: interrupted('canceled') }
            : row,
      ),
    )
  }

  function start(roles: LLMSystemConfig[], rpm: number) {
    if (!selection || active.current || !roles.length) return
    const model = selection.model
    const session = authSession
    const initial: Row[] = roles.map(({ role, model_name }) => ({ role, model: model ?? model_name, status: 'queued' }))
    setSelection(null)
    setRunning(true)
    setRows(initial)
    void perform(async signal => {
      const update = (role: string, change: Partial<Row>) => {
        if (!signal.aborted) setRows(current => current.map(row => (row.role === role ? { ...row, ...change } : row)))
      }
      for (const { role, revision } of roles) {
        if (signal.aborted) return
        if (session !== authSession) break
        update(role, { status: 'running' })
        let report: LLMEvalResult
        try {
          report = await runLLMEval(role, {
            revision,
            rpm,
            model_name: model,
            signal,
            onProgress: progress => update(role, { progress }),
          })
        } catch (error) {
          report = failure(error)
        }
        if (signal.aborted) return
        if (session !== authSession) {
          setRows([])
          break
        }
        update(role, { status: report.status, report })
        if (!report.completed) {
          setRows(current => current.map(row => (row.status === 'queued' ? { ...row, status: 'skipped' } : row)))
          break
        }
      }
      setRunning(false)
    })
  }
  return {
    busy,
    running,
    perform,
    cancel,
    rows,
    prepare(roles: LLMSystemConfig[], model?: string) {
      if (
        !active.current &&
        !selection &&
        roles.length &&
        roles.every(role => role.enabled && role.eval_case_count > 0 && role.revision != null)
      ) {
        setSelection({ roles, model })
      }
    },
    dialog: selection && <StartDialog selection={selection} close={() => setSelection(null)} start={start} />,
  }
}

export type LLMOperations = ReturnType<typeof useLLMOperations>

function StartDialog({
  selection,
  close,
  start,
}: {
  selection: Selection
  close: () => void
  start: (roles: LLMSystemConfig[], rpm: number) => void
}) {
  const { t } = useTranslation()
  const id = useId()
  const { roles, model } = selection
  const [checked, setChecked] = useState(() => new Set(roles.map(role => role.role)))
  const [rpm, setRpm] = useState(
    roles.some(role => role.backend_type === 'openai' || role.backend_type === 'anthropic') ? '5' : '0',
  )
  const selected = roles.filter(role => checked.has(role.role))
  const count = selected.reduce((sum, role) => sum + role.eval_case_count, 0)
  const valid = count > 0 && /^\d+$/.test(rpm) && Number(rpm) <= 600
  return (
    <ModalShell onClose={close} ariaLabelledBy={id} className="w-full mx-3 max-h-[90dvh] overflow-y-auto">
      <h3 id={id} className="text-lg font-medium">
        {t('llmSettings.actions.startEval')}
      </h3>
      <p className="text-sm break-all text-neutral-600 dark:text-neutral-300">{model ?? roles[0].model_name}</p>
      <div className="my-4 divide-y divide-neutral-200 dark:divide-neutral-700">
        {roles.map(role => (
          <label key={role.role} className="flex items-center gap-2 py-2 text-sm">
            {roles.length > 1 && (
              <input
                type="checkbox"
                className="accent-accent-DEFAULT"
                checked={checked.has(role.role)}
                onChange={event => {
                  const next = new Set(checked)
                  if (event.target.checked) next.add(role.role)
                  else next.delete(role.role)
                  setChecked(next)
                }}
              />
            )}
            <span className="flex-1">{t(`llmSettings.roles.${role.role}.label`)}</span>
            <span className="tabular-nums">{t('llmSettings.run.cases', { count: role.eval_case_count })}</span>
          </label>
        ))}
      </div>
      <p className="text-sm font-medium mb-4" aria-live="polite">
        {t('llmSettings.run.budget', { count, max: count * 3 })}
      </p>
      <label className="flex items-center gap-3 justify-between text-sm">
        {t('llmSettings.run.rpm')}
        <input
          type="number"
          min={0}
          max={600}
          step={1}
          required
          value={rpm}
          onChange={e => setRpm(e.target.value)}
          className="w-24 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 px-3 py-1.5 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        />
      </label>
      <p className="text-xs mt-1 text-neutral-600 dark:text-neutral-400">{t('llmSettings.run.pacing')}</p>
      <div className="flex flex-wrap justify-end gap-2 mt-5">
        <button type="button" className={secondary} onClick={close}>
          {t('common.cancel')}
        </button>
        <button
          type="button"
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          disabled={!valid}
          onClick={() => start(selected, Number(rpm))}
        >
          {t('llmSettings.run.start')}
        </button>
      </div>
    </ModalShell>
  )
}

function reason(report: Extract<LLMEvalResult, { completed: false }>, t: TFunction) {
  const { code, retry_after_s } = report
  switch (code) {
    case 'rate_limited':
      return retry_after_s
        ? t('chatPage.codes.rate_limited_retry', { retry_after_s })
        : t('chatPage.codes.rate_limited')
    case 'quota_exhausted':
      return t('chatPage.codes.quota_exhausted')
    case 'token_limit':
    case 'reasoning_limit':
      return t('llmSettings.run.outputLimit')
    case 'reasoning_no_output':
    case 'timeout':
    case 'context_budget':
    case 'filtered':
    case 'canceled':
    case 'busy':
    case 'config_changed':
    case 'storage_error':
    case 'coordination_unavailable':
    case 'provider_error':
    case 'invalid_response':
      return t(`llmSettings.run.${code}`)
    default:
      return t('llmSettings.run.unknown')
  }
}

export function failedCasesFromReport(report?: { failed_cases?: unknown }): string[] {
  const raw = report?.failed_cases
  return Array.isArray(raw) ? raw.filter(item => typeof item === 'string' && /^[a-z0-9_]{1,100}$/.test(item)) : []
}

export function EvaluationSummary({ operations, roles }: { operations: LLMOperations; roles: LLMSystemConfig[] }) {
  const { t } = useTranslation()
  const stop = useRef<HTMLButtonElement>(null)
  const rows = operations.rows.filter(row => roles.some(config => config.role === row.role))
  const running = operations.running && rows.some(row => row.status === 'running')
  useEffect(() => {
    if (running) stop.current?.focus()
  }, [running])
  if (!rows.length) return null
  return (
    <section className="mt-4 border-t border-neutral-200 dark:border-neutral-700 pt-3 space-y-2 text-sm">
      <div className="flex items-center justify-between gap-2">
        <h4 className="font-medium">{t('llmSettings.run.title')}</h4>
        {running && (
          <button type="button" ref={stop} className={secondary} onClick={operations.cancel}>
            {t('llmSettings.run.stop')}
          </button>
        )}
      </div>
      <ul className="space-y-2" aria-live="polite" aria-relevant="text additions">
        {rows.map(({ role, model, status, progress, report }) => {
          const cases = failedCasesFromReport(report)
          const active = status === 'running'
          const step =
            active && progress
              ? Math.min(progress.total, progress.finished + (progress.phase === 'checked' ? 0 : 1))
              : 0
          return (
            <li key={role}>
              <div className="flex items-center flex-wrap gap-2">
                <span className="min-w-0 flex-1 wrap-anywhere">
                  {t(`llmSettings.roles.${role}.label`)} {model}
                </span>
                {active && <Spinner className="text-accent-DEFAULT motion-reduce:animate-none" />}
                <span
                  className={
                    status === 'passed'
                      ? 'text-green-700 dark:text-green-300'
                      : status === 'failed'
                        ? 'text-rose-700 dark:text-rose-300'
                        : ''
                  }
                >
                  {active && progress
                    ? t(progress.phase === 'waiting' ? 'llmSettings.run.waiting' : 'llmSettings.run.progress', {
                        step,
                        total: progress.total,
                        attempts: progress.attempts,
                      })
                    : t(`llmSettings.run.${status}`)}
                </span>
              </div>
              {report?.status === 'interrupted' && (
                <p className="text-amber-700 dark:text-amber-300">{reason(report, t)}</p>
              )}
              {cases.length > 0 && (
                <p className="text-xs break-words">
                  {t('llmSettings.eval.failedCasesList', { cases: cases.join(', ') })}
                </p>
              )}
              {report?.reasoning_effort_omitted && <p className="text-xs">{t('llmSettings.run.omitted')}</p>}
            </li>
          )
        })}
      </ul>
    </section>
  )
}
