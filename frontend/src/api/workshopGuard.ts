import { ApiError } from '@/api/client'
import type { WorkshopIssue, WorkshopTarget } from './workshopTypes'

/** Problem code of a legacy write that the workshop now records with a preview. */
const WORKSHOP_PREVIEW_REQUIRED_CODE = 'workshop_preview_required'

/** Most changes one workshop preview or commit accepts; the server answers 422 workshop_invalid above it. */
export const MAX_WORKSHOP_CHANGES = 500
/** The most entries the server returns on one page of a workshop list. */
export const WORKSHOP_PAGE_LIMIT = 200

/** The recorded entry a refused change contradicts, as far as the server names it. */
export interface ContradictedEntry {
  target: WorkshopTarget
  operationId?: string
  at?: string
  /** The name of the target, by its id like the names of a preview. */
  names?: Record<string, { name: string; number?: number }>
}

/**
 * Why the server refused a write on an account that keeps its equipment in
 * the workshop. `previewRequired` names what the workshop has to decide and,
 * where the server or the address tells, the gear or part concerned. `invalid`
 * names the violated condition; `importing` is set only when the server knows
 * that an import of the account is running.
 */
export type WorkshopWriteProblem =
  | { kind: 'previewRequired'; reason?: string; issues: WorkshopIssue[]; target?: WorkshopTarget }
  | { kind: 'busy' | 'changed'; importing?: true }
  | { kind: 'invalid'; reason?: string; issues: WorkshopIssue[]; entry?: ContradictedEntry }
  | { kind: 'notFound' }

const uuid = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
const partPath = new RegExp(`/gear/components/(${uuid})(?:/|$)`, 'i')
const gearPath = new RegExp(`/gear/(${uuid})(?:/|$)`, 'i')

/** The gear or part a refused legacy write addressed, read from the problem's request path. */
function addressed(instance: unknown): WorkshopTarget | undefined {
  if (typeof instance !== 'string') return undefined
  const part = partPath.exec(instance)
  if (part) return { kind: 'part', id: part[1] }
  const gear = gearPath.exec(instance)
  return gear ? { kind: 'gear', id: gear[1] } : undefined
}

function issuesOf(value: unknown): WorkshopIssue[] {
  return Array.isArray(value)
    ? value.filter(
        (issue): issue is WorkshopIssue =>
          !!issue && typeof issue === 'object' && typeof (issue as WorkshopIssue).code === 'string',
      )
    : []
}

/** The name the server sends along for an item, if it is one. */
function sentName(names: unknown, id: string) {
  const sent = (names as Record<string, unknown> | null | undefined)?.[id]
  const { name, number } = (sent ?? {}) as Record<string, unknown>
  if (typeof name !== 'string' || !name) return undefined
  return { [id]: { name, number: typeof number === 'number' ? number : undefined } }
}

function entryOf({ partId, gearId, operationId, at, names }: Record<string, unknown>): ContradictedEntry | undefined {
  const text = (value: unknown) => (typeof value === 'string' && value ? value : undefined)
  const part = text(partId)
  const id = part ?? text(gearId)
  if (!id) return undefined
  const time = text(at)
  return {
    target: { kind: part ? 'part' : 'gear', id },
    operationId: text(operationId),
    at: time && !Number.isNaN(Date.parse(time)) ? time : undefined,
    names: sentName(names, id),
  }
}

/**
 * Maps the workshop's answers to a write: problem+json bodies of the original
 * gear routes carry `code` with their members beside it, the workshop routes
 * `error` with `details`. Anything else is not
 * a workshop problem and returns undefined.
 */
export function workshopWriteProblem(err: unknown): WorkshopWriteProblem | undefined {
  if (!(err instanceof ApiError) || !err.json) return undefined
  const code = err.json.code ?? err.json.error
  const details = { ...err.json, ...(err.json.details as Record<string, unknown> | undefined) }
  const reason = typeof details.reason === 'string' ? details.reason : undefined
  const importing = details.running === 'import' ? { importing: true as const } : {}
  switch (code) {
    case WORKSHOP_PREVIEW_REQUIRED_CODE: {
      if (err.status !== 409) return undefined
      const issues = issuesOf(details.issues)
      const issueTarget = issues.find(issue => issue.target?.kind === 'gear' || issue.target?.kind === 'part')?.target
      return {
        kind: 'previewRequired',
        reason,
        issues,
        target: issueTarget ?? addressed(err.json.instance),
      }
    }
    case 'workshop_rotation_position':
      // The request names only the gear, which has several rotations.
      return err.status === 409 ? { kind: 'previewRequired', reason: 'rotation', issues: [] } : undefined
    case 'workshop_busy':
      return err.status === 409 ? { kind: 'busy', ...importing } : undefined
    case 'workshop_changed':
      return err.status === 409 ? { kind: 'changed', ...importing } : undefined
    case 'workshop_invalid':
      return err.status === 422
        ? { kind: 'invalid', reason, issues: issuesOf(details.issues), entry: entryOf(details) }
        : undefined
    case 'workshop_not_found':
      return err.status === 404 ? { kind: 'notFound' } : undefined
    default:
      return undefined
  }
}

const assignmentCode = 'workshop_assignment_'

/** What the history of a piece of gear says about the start of an activity that it cannot be assigned to. */
export type GearAssignmentBlock = 'stored' | 'retired' | 'other'

/**
 * Why the server refused to assign gear to an activity: its history records
 * that it was not in use then. Repeating the request cannot help; only other
 * gear or a corrected history does.
 */
export function gearAssignmentBlock(err: unknown): GearAssignmentBlock | undefined {
  if (!(err instanceof ApiError) || err.status !== 409) return undefined
  const code = err.json?.code
  if (typeof code !== 'string' || !code.startsWith(assignmentCode)) return undefined
  const state = code.slice(assignmentCode.length)
  return state === 'stored' || state === 'retired' ? state : 'other'
}
