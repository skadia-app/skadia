import { useEffect, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { TriangleAlert } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import { useWorkshopScope } from '@/api/workshop'
import { workshopWriteProblem, type WorkshopWriteProblem } from '@/api/workshopGuard'
import { workshopProblemMessage, workshopRecovery } from './workshopProblem'
import { primaryClass, secondaryClass } from './controls'
import { GEAR_READ_KEYS } from '@/lib/queryKeys'
import type { useHeldDraft } from './HeldDraft'
import { WorkshopTakeoverNotice } from './WorkshopTakeoverNotice'
import { workshopTargetHref } from './workshopLinks'
import type { WorkshopTakeoverState } from '@/api/workshop'

/**
 * Watches the writes of a page with the original editors. When the server
 * answers that a change now belongs in the workshop, or that the workshop
 * could not take it, the page explains why instead of failing silently.
 */
export function useWorkshopRequired(enabled = true) {
  const client = useQueryClient()
  const scope = useWorkshopScope()
  const navigate = useNavigate()
  const [problem, setProblem] = useState<WorkshopWriteProblem>()
  useEffect(() => {
    if (!enabled) return
    return client.getMutationCache().subscribe(event => {
      if (event.type !== 'updated' || event.action.type !== 'error') return
      const next = workshopWriteProblem(event.action.error)
      if (next) setProblem(next)
    })
  }, [client, enabled])
  function reload() {
    void scope.invalidate(GEAR_READ_KEYS)
  }
  /** Loads the workshop and, when the refused write named a gear or part, opens it there. */
  function open() {
    const target = problem?.kind === 'previewRequired' ? problem.target : undefined
    setProblem(undefined)
    reload()
    if (target) navigate(workshopTargetHref(target))
  }
  const active = enabled ? problem : undefined
  return {
    problem: active,
    required: !!active,
    open,
    reload: () => {
      setProblem(undefined)
      reload()
    },
    dismiss: () => setProblem(undefined),
  }
}

const tones = {
  warning: 'border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200',
  error: 'border-rose-200 bg-rose-50 text-rose-800 dark:border-rose-800 dark:bg-rose-950/30 dark:text-rose-200',
}

/** A notice above a page with the original editors, with what helps beside it. */
function Notice({
  tone = 'warning',
  text,
  children,
}: {
  tone?: keyof typeof tones
  text: string
  children: ReactNode
}) {
  return (
    <div role="alert" className={`flex flex-wrap items-start gap-2 rounded-lg border px-3 py-2 text-sm ${tones[tone]}`}>
      <TriangleAlert className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
      <p className="min-w-0 flex-1">{text}</p>
      <div className="flex flex-wrap gap-2">{children}</div>
    </div>
  )
}

export function WorkshopRequiredNotice({
  problem = { kind: 'previewRequired', issues: [] },
  onOpen,
  onReload,
  onDismiss,
}: {
  problem?: WorkshopWriteProblem
  onOpen: () => void
  onReload?: () => void
  onDismiss: () => void
}) {
  const { t } = useTranslation()
  const recovery = workshopRecovery(problem)
  // After a busy moment the form itself saves again; the other steps leave it.
  const reloads = (recovery === 'reload' || problem.kind === 'notFound') && !!onReload
  const opens = !reloads && (recovery === 'record' || recovery === 'edit')
  return (
    <Notice tone={problem.kind === 'invalid' ? 'error' : 'warning'} text={workshopProblemMessage(problem, t)}>
      {(opens || reloads) && (
        <button type="button" className={primaryClass} onClick={reloads ? onReload : onOpen}>
          {t(reloads ? 'workshop.detail.required.reload' : 'workshop.detail.required.open')}
        </button>
      )}
      <button type="button" className={secondaryClass} onClick={onDismiss}>
        {t('common.close')}
      </button>
    </Notice>
  )
}

/**
 * Shown above the original page when the workshop could not be read. The
 * account may already keep its history there, so the stored details can be
 * out of date; a retry loads the workshop again.
 */
function WorkshopUnavailableNotice({ onRetry }: { onRetry: () => void }) {
  const { t } = useTranslation()
  return (
    <Notice text={t('workshop.detail.unavailable')}>
      <button type="button" className={secondaryClass} onClick={onRetry}>
        {t('common.retry')}
      </button>
    </Notice>
  )
}

/**
 * The one notice above an original page: a refused write first, then entries
 * kept open, then a workshop that could not be read (`onRetry` set), then the
 * state of the takeover.
 */
export function WorkshopAccountNotice({
  required,
  held,
  onRetry,
  takeover,
}: {
  required: ReturnType<typeof useWorkshopRequired>
  held: ReturnType<typeof useHeldDraft>
  onRetry?: () => void
  takeover?: WorkshopTakeoverState
}) {
  if (required.required)
    return (
      <WorkshopRequiredNotice
        problem={required.problem}
        onOpen={() => (held.release() ? required.reload() : required.open())}
        onReload={required.reload}
        onDismiss={required.dismiss}
      />
    )
  if (held.held) return held.notice
  return onRetry ? <WorkshopUnavailableNotice onRetry={onRetry} /> : <WorkshopTakeoverNotice takeover={takeover} />
}
