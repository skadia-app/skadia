import type { TFunction } from 'i18next'
import { type QueryClient, useInfiniteQuery } from '@tanstack/react-query'
import { type AgentOperation, type AgentOperationAccess, getAgentOperations } from '@/api/agentOperations'
import { ApiError } from '@/api/client'
import { invalidateTagLifecycleQueries } from '@/lib/tagInvalidation'
import { answerMissing, EXTERNAL_AGENTS_KEY, externalAccessError } from './externalAgents'

export const AGENT_CHANGES_KEY = `${EXTERNAL_AGENTS_KEY}.changes`

export const AGENT_OPERATIONS_KEY = ['agent-access', 'operations'] as const
const PAGE_SIZE = 10

/** Newest first. Programs send changes at any time, so the list is never taken as fresh. */
export function useAgentOperations(status: 'pending' | 'all', accessId?: string) {
  return useInfiniteQuery({
    queryKey: [...AGENT_OPERATIONS_KEY, status, accessId ?? ''],
    queryFn: ({ pageParam }) => getAgentOperations({ status, accessId, before: pageParam, limit: PAGE_SIZE }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: last => last.next_before ?? undefined,
    staleTime: 0,
    refetchInterval: 30_000,
  })
}

/** The approval only hands it over to the background. */
const BACKGROUND_TOOL = 'apply_automation_rule_retroactively'

/** Names what became of a change, as key below `changes.states`. */
export function changeStateKey({ state, needs_approval, tool }: AgentOperation): string {
  if (state !== 'executed') return state
  if (!needs_approval) return 'direct'
  return tool === BACKGROUND_TOOL ? 'started' : 'approved'
}

/** Names may repeat, so accesses with the same one are numbered. `accesses` is the list the server sends with changes. */
export function accessLabel(access: AgentOperationAccess, accesses: AgentOperationAccess[], t: TFunction): string {
  const same = accesses.filter(other => other.name === access.name)
  return same.length > 1
    ? t(`${AGENT_CHANGES_KEY}.history.sameName`, { name: access.name, number: same.indexOf(access) + 1 })
    : access.name
}

/** The name at the time of the change, and the present one if the access was renamed since. */
export function changeAccessName(access: AgentOperationAccess, accesses: AgentOperationAccess[], t: TFunction): string {
  const present = accesses.find(other => other.id === access.id)
  if (!present) return access.name
  const current = accessLabel(present, accesses, t)
  return present.name === access.name ? current : t(`${AGENT_CHANGES_KEY}.renamed`, { name: access.name, current })
}

const ERROR_CODES: ReadonlySet<string> = new Set([
  'operation_unavailable',
  'operation_outdated',
  'operation_invalid',
  'operation_workshop_overtaken',
  'operation_busy',
  'operation_not_found',
])

/** After a change was made, or may have been: tags, rules, activities and routing profiles can all be different. */
export function invalidateChangedData(client: QueryClient): void {
  invalidateTagLifecycleQueries(client)
  void client.invalidateQueries({ queryKey: ['routing-profiles'] })
}

/** The request is gone. Any other 404 comes from a server instance that does not know these addresses. */
export function requestGone(error: unknown): boolean {
  return error instanceof ApiError && error.json?.code === 'operation_not_found'
}

/** Whether the change may have been made although the decision failed. */
export function outcomeUnclear(error: unknown): boolean {
  return answerMissing(error) || (error instanceof ApiError && error.json?.code === 'operation_unclear')
}

export function changeError(error: unknown, t: TFunction): string {
  if (outcomeUnclear(error)) return t(`${AGENT_CHANGES_KEY}.errors.operation_unclear`)
  const problem = error instanceof ApiError ? error.json : undefined
  const code = problem?.code
  if (code === 'operation_area_closed') {
    const areas = Array.isArray(problem?.areas) ? problem.areas : []
    return t(`${AGENT_CHANGES_KEY}.errors.operation_area_closed`, {
      areas: areas.map(area => t(`components.agentRights.scopes.${String(area)}.label`)).join(', '),
    })
  }
  if (typeof code === 'string' && ERROR_CODES.has(code)) return t(`${AGENT_CHANGES_KEY}.errors.${code}`)
  return externalAccessError(error, t)
}
