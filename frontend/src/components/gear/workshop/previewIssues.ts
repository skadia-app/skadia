import type { WorkshopPreview } from '@/api/workshop'
import { targetKey } from './rows'

/**
 * Earlier notices the review lists: a moved activity of a recorded change, and parts without a position, which the
 * review groups per equipment. Other earlier warnings have no case there, so the preview does not point to them.
 */
const reviewedCodes = new Set(['activity_time_changed', 'chooseSlot'])

/** Equipment and parts the previewed change acts on: the targets of its operations and the parts they move or work on. */
function changedTargets(preview: WorkshopPreview) {
  const keys = new Set<string>()
  const addPart = (id: string) => keys.add(targetKey({ kind: 'part', id }))
  for (const op of preview.operations ?? []) {
    if (op.target?.id) keys.add(targetKey(op.target))
    for (const move of op.data?.moves ?? []) addPart(move.partId)
    for (const action of op.data?.actions ?? []) {
      addPart(action.partId)
      if (action.replacementPartId) addPart(action.replacementPartId)
    }
  }
  return keys
}

/** The points of a preview, sorted by what they mean for confirming it. */
export function previewIssues(preview: WorkshopPreview) {
  const issues = preview.issues ?? []
  const changed = changedTargets(preview)
  const existing = (scope?: string) => scope === 'existing'
  return {
    /** Confirming waits until these are settled. */
    blocked: issues.some(issue => issue.severity === 'blocking'),
    /**
     * Issues the change raises. An issue the account already had belongs to the review and shows here only while
     * it blocks confirming.
     */
    shown: issues.filter(issue => !existing(issue.scope) || issue.severity === 'blocking'),
    /**
     * Whether the review lists an earlier notice about something this change acts on. Notices about other equipment
     * or parts of the account are not repeated in every preview.
     */
    reviewed: issues.some(
      issue =>
        existing(issue.scope) &&
        issue.severity !== 'blocking' &&
        reviewedCodes.has(issue.code) &&
        changed.has(targetKey(issue.target)),
    ),
  }
}
