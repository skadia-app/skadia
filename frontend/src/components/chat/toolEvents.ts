import { isConfirmationSource, type PersistedToolCall, type ToolResultStatus } from '@/api/chat'
import type { ToolConfirmRequest } from './ChatToolConfirm'

export interface StreamToolCall extends PersistedToolCall {
  running?: boolean
}

export interface ToolEvent extends ToolResultStatus {
  type: string
  id?: string
  summary_params?: Record<string, string | number>
  preview?: unknown
  expires_at_iso?: string
  confirmation_source?: string
  auto_confirm_reason?: string
  session_auto_confirm_offer?: boolean
  model_identity_hash?: string
  tool?: string
  tool_call_id?: string
  confirmation_id?: string
  args?: unknown
  summary?: string
  reason?: string
}

// Providers can reuse an ID even within a single reply. Only pair an
// unambiguous, unfinished start. A result can also arrive on its own.
export function applyToolEvent(calls: StreamToolCall[] = [], event: ToolEvent): StreamToolCall[] {
  const { call_index, tool_call_id: id, tool = '' } = event
  if (event.type === 'chat.tool_call') {
    return [...calls, { call_index, id, tool, args: event.args, running: true }]
  }

  const matches = calls.filter(c => c.running && c.call_index === call_index && c.id === id && c.tool === tool)
  const start = matches.length === 1 ? matches[0] : undefined
  const completed: StreamToolCall = {
    call_index,
    id,
    tool,
    args: start?.args,
    result: event.summary,
    outcome: event.outcome,
    source: event.source,
    coverage: event.coverage,
    details_limited: event.details_limited,
    preview_only: event.preview_only,
    reason_code: event.reason_code,
  }
  return start ? calls.map(c => (c === start ? completed : c)) : [...calls, completed]
}

export function closeUnanswered(request: ToolConfirmRequest): ToolConfirmRequest {
  return request.status === 'pending' ? { ...request, status: 'unknown', readOnly: true } : request
}

export function finishToolConfirmation(
  requests: ToolConfirmRequest[] | undefined,
  event: ToolEvent,
  messageID: string,
) {
  if (event.type !== 'chat.tool_result' || (event.id && event.id !== messageID) || !event.call_index) return requests
  return requests?.map(r =>
    r.callIndex === event.call_index &&
    r.toolCallID === event.tool_call_id &&
    r.tool === event.tool &&
    (!event.confirmation_id || event.confirmation_id === r.confirmationID)
      ? closeUnanswered(r)
      : r,
  )
}

function recordConfirmation(requests: ToolConfirmRequest[] = [], request: ToolConfirmRequest) {
  const match = requests.find(
    r =>
      r.sessionID === request.sessionID &&
      r.callIndex === request.callIndex &&
      r.toolCallID === request.toolCallID &&
      r.confirmationID === request.confirmationID,
  )
  if (match) return requests
  return [
    ...requests.map(r =>
      r.sessionID === request.sessionID && r.toolCallID === request.toolCallID ? closeUnanswered(r) : r,
    ),
    request,
  ]
}

export function resolveConfirmation(requests: ToolConfirmRequest[] = [], event: ToolEvent): ToolConfirmRequest[] {
  const matches = requests.filter(
    r =>
      (r.status === 'pending' || r.status === 'unknown') &&
      r.callIndex === event.call_index &&
      r.toolCallID === event.tool_call_id &&
      r.confirmationID === event.confirmation_id &&
      r.tool === event.tool,
  )
  if (matches.length !== 1) return requests
  const status =
    event.type === 'chat.tool_confirmed' ? 'confirmed' : event.reason === 'timeout' ? 'expired' : 'declined'
  return requests.map(r => (r === matches[0] ? { ...r, status, reason: event.reason, readOnly: true } : r))
}

export function applyConfirmationEvent(
  requests: ToolConfirmRequest[] = [],
  evt: ToolEvent,
  messageID: string,
  streamSessionId: string,
  fallback: string,
) {
  if (evt.id && evt.id !== messageID) return requests
  if (evt.type === 'chat.tool_confirmed' || evt.type === 'chat.tool_declined') return resolveConfirmation(requests, evt)
  const automatic = evt.type === 'chat.tool_auto_confirmed'
  const source = isConfirmationSource(evt.confirmation_source) ? evt.confirmation_source : undefined
  if (automatic && !source) return requests
  const request: ToolConfirmRequest = {
    callIndex: evt.call_index,
    confirmationID: evt.confirmation_id,
    toolCallID: evt.tool_call_id ?? '',
    tool: evt.tool ?? '',
    preview: evt.preview,
    summary: evt.summary ?? fallback,
    summaryParams: evt.summary_params,
    expiresAtISO: evt.expires_at_iso ?? '',
    sessionID: streamSessionId,
    status: automatic ? 'confirmed' : 'pending',
    readOnly: automatic || !evt.tool_call_id,
    source: automatic ? source : undefined,
    autoConfirmReason: evt.auto_confirm_reason,
    sessionAutoConfirmOffer: evt.session_auto_confirm_offer === true,
    modelIdentityHash: evt.model_identity_hash || undefined,
  }
  return recordConfirmation(requests, request)
}
