import type { TFunction } from 'i18next'
import type { WorkshopIssue, WorkshopPreview } from '@/api/workshop'
import type { WorkshopWriteProblem } from '@/api/workshopGuard'
import { previewIssues } from './previewIssues'
import { workshopProblemMessage, workshopRecovery } from './workshopProblem'

/** Why the server does not take a change as it was entered, for the editor it goes back to. */
export type Refusal = { issues: readonly WorkshopIssue[] } | { problem: WorkshopWriteProblem }

/** What keeps a reviewed change from being confirmed until its entries change. */
export function previewRefusal(preview: WorkshopPreview): Refusal | undefined {
  if (!previewIssues(preview).blocked) return undefined
  return { issues: (preview.issues ?? []).filter(issue => issue.severity === 'blocking') }
}

/** A refused request that needs other entries; one that only needs to be sent again is no refusal. */
export function problemRefusal(problem: WorkshopWriteProblem): Refusal | undefined {
  return workshopRecovery(problem) === 'edit' ? { problem } : undefined
}

/** The part of the editor that settles a refusal. */
export type RefusedField = 'time' | 'place' | 'work' | 'identity' | 'other'

const fields: Record<Exclude<RefusedField, 'other'>, readonly string[]> = {
  // The records before or after the chosen time contradict the change.
  time: [
    'time',
    'history',
    'activity_time',
    'activity_status_conflict',
    'dependentOperation',
    'replacement_follower',
    'missingMount',
    'notMounted',
    'inactiveFill',
    'inactivePurchase',
    'mountOverlap',
    'mountCovered',
    'mountIneffective',
    'mountRetired',
    'mountConsumed',
  ],
  place: [
    'exclusiveAlternative',
    'incompatiblePreset',
    'incompatibleScope',
    'incompatibleType',
    'incompatibleBehavior',
    'incompatibleTemplate',
    'incompatibleSpeed',
    'unknownParentType',
    'unknownGearType',
    'invalidParent',
    'fillRequiresAssembly',
    'unknownSlot',
    'chooseSlot',
    'excludedSlot',
  ],
  work: [
    'chooseFillDisposition',
    'invalidRenewal',
    'fillStillMounted',
    'fillTransfer',
    'openAssembly',
    'confirmClosed',
    'invalidVolume',
    'initialFillRequired',
    'incompatiblePurchase',
    'invalidRepair',
    'notSet',
    'invalidCount',
    'confirmUnknownSize',
    'replaceSet',
  ],
  identity: ['identity', 'unknownPartType', 'invalidSpeed', 'invalidSetSize'],
}

function fieldOf(code: string | undefined): RefusedField {
  const known = (Object.keys(fields) as (keyof typeof fields)[]).find(field => code && fields[field].includes(code))
  return known ?? 'other'
}

/** The reasons of a refusal in words, each once, by the field they belong to. */
export function refusalMessages(refusal: Refusal, t: TFunction): Partial<Record<RefusedField, string[]>> {
  const { problem, issues } =
    'problem' in refusal ? { problem: refusal.problem, issues: [] } : { ...refusal, problem: undefined }
  const reasons = problem
    ? [[fieldOf('reason' in problem ? problem.reason : undefined), workshopProblemMessage(problem, t)] as const]
    : issues.map(
        issue =>
          [fieldOf(issue.code), t([`workshop.changes.issues.${issue.code}`, 'workshop.changes.issues.other'])] as const,
      )
  const messages: Partial<Record<RefusedField, string[]>> = {}
  for (const [field, message] of reasons)
    if (!messages[field]?.includes(message)) messages[field] = [...(messages[field] ?? []), message]
  return messages
}
