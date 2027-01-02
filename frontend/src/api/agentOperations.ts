import { apiClient } from './client'

/** The access a change came through. Its ID stays when the access has ended. */
export interface AgentOperationAccess {
  id: string
  name: string
  ended: boolean
}

/** `ended`: the access was ended while the change was waiting. */
type AgentOperationState = 'pending' | 'executed' | 'declined' | 'expired' | 'ended'

/** A change that a program outside Skadia made or asked for. */
export interface AgentOperation {
  id: number
  /** With the name the access had at that time. */
  access: AgentOperationAccess
  tool: string
  state: AgentOperationState
  /** False for a change that ran without asking. */
  needs_approval: boolean
  requested_at: string
  completed_at: string | null
  /** The last three are set only while the change is pending. */
  expires_at: string | null
  /** English text for tools this interface has no own text for. */
  summary: string
  summary_params: Record<string, string | number> | null
  preview: unknown
  preview_hash: string | null
}

export interface AgentOperationPage {
  operations: AgentOperation[]
  /** `before` of the next page, `null` on the last. */
  next_before: number | null
  /** Every access that ever sent a change, with its present or last name. */
  accesses: AgentOperationAccess[]
}

export interface AgentOperationDecision {
  /** As it is now, also when somebody else decided first. */
  operation: AgentOperation
  /** Nothing ran: the content is no longer the one that was approved and needs another decision. */
  changed: boolean
}

export function getAgentOperations(query: {
  status: 'pending' | 'all'
  accessId?: string
  before?: number
  limit: number
}): Promise<AgentOperationPage> {
  const params = new URLSearchParams({ status: query.status, limit: String(query.limit) })
  if (query.accessId) params.set('access_id', query.accessId)
  if (query.before !== undefined) params.set('before', String(query.before))
  return apiClient<AgentOperationPage>(`/agent/operations?${params}`)
}

// A 401 comes before the decision, so both calls may repeat after a token refresh.
export function approveAgentOperation(id: number, previewHash: string): Promise<AgentOperationDecision> {
  return apiClient<AgentOperationDecision>(`/agent/operations/${id}/approve`, {
    method: 'POST',
    body: { preview_hash: previewHash },
    retryAfterRefresh: true,
  })
}

export function declineAgentOperation(id: number): Promise<AgentOperationDecision> {
  return apiClient<AgentOperationDecision>(`/agent/operations/${id}/decline`, {
    method: 'POST',
    retryAfterRefresh: true,
  })
}
