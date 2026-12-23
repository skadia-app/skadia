import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import { MAX_WORKSHOP_CHANGES, workshopWriteProblem, type WorkshopWriteProblem } from '@/api/workshopGuard'

/**
 * The next step after a refused change. `retry` waits a moment and sends the
 * same entries again, `reload` checks them against the current data, `record` needs the workshop's
 * own editors, and `edit` needs other entries, so repeating is no use.
 */
export type WorkshopRecovery = 'retry' | 'reload' | 'record' | 'edit'

const invalidRecovery: Partial<Record<string, WorkshopRecovery>> = {
  not_active: 'reload',
  decision: 'reload',
  unsettled: 'reload',
}

export function workshopRecovery(problem: WorkshopWriteProblem): WorkshopRecovery {
  switch (problem.kind) {
    case 'busy':
      return 'retry'
    case 'changed':
      return 'reload'
    case 'previewRequired':
      return 'record'
    case 'invalid':
      return (problem.reason && invalidRecovery[problem.reason]) || 'edit'
    case 'notFound':
      return 'edit'
  }
}

const previewReasons = new Set(['history', 'mount', 'cost', 'review', 'rotation'])

const invalidReasons = new Set([
  'request',
  'too_many_changes',
  'time',
  'not_active',
  'data',
  'identity',
  'decision',
  'already_decided',
  'activity_time',
  'history',
  'unsettled',
])

/** What happened, in words that also tell how to go on. */
export function workshopProblemMessage(problem: WorkshopWriteProblem, t: TFunction) {
  switch (problem.kind) {
    case 'previewRequired':
      return problem.reason && previewReasons.has(problem.reason)
        ? t(`workshop.detail.required.reasons.${problem.reason}`)
        : t('workshop.detail.required.message')
    case 'invalid': {
      const reason = problem.reason && invalidReasons.has(problem.reason) ? problem.reason : 'other'
      return t(`workshop.problems.invalid.${reason}`, { max: MAX_WORKSHOP_CHANGES })
    }
    case 'notFound':
      return t('workshop.problems.notFound')
    default:
      return t(`workshop.problems.${problem.importing ? 'importing' : problem.kind}`)
  }
}

/**
 * Why a preview or commit was refused. `unauthorized` ends the attempt;
 * `failed` covers lost connections, timeouts and server errors, after which a
 * commit may have been saved all the same.
 */
export function previewFailure(error: unknown): WorkshopWriteProblem | 'unauthorized' | 'failed' {
  const problem = workshopWriteProblem(error)
  if (problem) return problem
  if (!(error instanceof ApiError) || error.status >= 500 || error.status === 408 || error.status === 429)
    return 'failed'
  if (error.status === 401 || error.status === 403) return 'unauthorized'
  if (error.status === 409) return { kind: 'changed' }
  if (error.status === 404) return { kind: 'notFound' }
  return { kind: 'invalid', issues: [] }
}
