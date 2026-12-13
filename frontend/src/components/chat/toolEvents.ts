import type { PersistedToolCall, ToolResultStatus } from '@/api/chat'
import type { ToolConfirmRequest } from './ChatToolConfirm'

export interface StreamToolCall extends PersistedToolCall {
  running?: boolean
}

export interface ToolEvent extends ToolResultStatus {
  type: string
  tool?: string
  tool_call_id?: string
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

export function recordConfirmation(requests: ToolConfirmRequest[] = [], request: ToolConfirmRequest) {
  if (request.callIndex && requests.some(r => r.callIndex === request.callIndex)) {
    return requests.map(r => (r.callIndex === request.callIndex ? request : r))
  }
  return [...requests, request]
}

export function resolveConfirmation(requests: ToolConfirmRequest[] = [], event: ToolEvent): ToolConfirmRequest[] {
  const pending = requests.filter(
    r => r.status === 'pending' && r.callIndex === event.call_index && r.toolCallID === event.tool_call_id,
  )
  const status =
    event.type === 'chat.tool_confirmed' ? 'confirmed' : event.reason === 'timeout' ? 'expired' : 'declined'
  if (pending.length === 1) {
    return requests.map(r => (r === pending[0] ? { ...r, status, reason: event.reason, readOnly: true } : r))
  }
  return requests
}
