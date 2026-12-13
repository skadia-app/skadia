import { apiClient } from '@/api/client'

export interface ChatSession {
  id: string
  title: string | null
  created_at: string
  updated_at: string
}

export interface ChatTokenUsage {
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
}

export interface ToolResultStatus {
  call_index?: number
  outcome?: 'succeeded' | 'failed' | 'blocked' | 'declined' | 'not_executed' | 'unknown'
  coverage?: 'complete' | 'partial' | 'unknown'
  details_limited?: boolean
  source?: 'live' | 'prior_action' | 'replay'
  preview_only?: boolean
  reason_code?: string
}

export interface PersistedToolCall extends ToolResultStatus {
  id?: string
  tool: string
  args?: unknown
  result?: string
}

export interface PersistedLoadedTools {
  names: string[]
  reason?: string
  mode?: string
  preselected_from?: Record<string, string>
  evicted?: string[]
}

// Sources of a write that ran without a click; user confirmations carry none.
const CONFIRMATION_SOURCES = ['auto_single', 'auto_all', 'auto_session'] as const
export type ConfirmationSource = (typeof CONFIRMATION_SOURCES)[number]

export function isConfirmationSource(value: unknown): value is ConfirmationSource {
  return CONFIRMATION_SOURCES.some(source => source === value)
}

export interface PersistedConfirmation {
  call_index?: number
  tool_call_id: string
  tool: string
  summary: string
  summary_params?: Record<string, string | number>
  preview?: unknown
  expires_at_iso?: string
  status: 'confirmed' | 'declined' | 'expired'
  reason?: string
  source?: ConfirmationSource
}

export interface PersistedChatMetadata {
  read_status?: 'none' | 'failed' | 'mixed' | 'available' | 'unknown'
  auxiliary_read?: boolean
  loaded_tools?: PersistedLoadedTools
  confirmations?: PersistedConfirmation[]
  usage?: ChatTokenUsage
  context_usage?: ChatTokenUsage
  hops?: number
  stop_reason?: 'completed' | 'hop_limit'
  context_window?: number
  code?: string
  // code_text is the English fallback of the code, appended to the content;
  // the view replaces only this part.
  code_text?: string
  params?: Record<string, string | number>
}

export interface ChatMessage {
  id: string
  session_id: string
  role: 'user' | 'assistant' | 'tool'
  content: string
  tool_calls?: PersistedToolCall[]
  sources?: string[]
  metadata?: PersistedChatMetadata
  is_error?: boolean
  created_at: string
}

export interface ChatPreferences {
  chat_expose_document_extracted_data: boolean
  chat_write_tools_enabled: boolean
  chat_allowed_write_tools: string[]
}

// Ordered from least to most permissive.
export const WRITE_TRUST_LEVELS = ['ask', 'auto_single', 'auto_all'] as const
export type WriteTrustLevel = (typeof WRITE_TRUST_LEVELS)[number]
// Levels that let changes run without asking; setting one needs the model hash.
export type WriteTrustGrantLevel = Exclude<WriteTrustLevel, 'ask'>

// Why the stored level is not (fully) in effect. foreign_content only appears
// when the request names a session.
export type WriteTrustInactiveReason = 'model_not_trusted' | 'instance_limit' | 'foreign_content' | 'model_unavailable'

export interface WriteTrustModel {
  identity_hash: string
  model_label: string
  level: WriteTrustGrantLevel
  active: boolean
  created_at: string
  updated_at: string
}

export interface WriteTrustSessionState {
  session_id: string
  auto_confirm_single: boolean
  foreign_content: boolean
}

export interface ChatWriteTrust {
  active_model_label: string | null
  active_identity_hash: string | null
  level: WriteTrustLevel
  effective_level: WriteTrustLevel
  inactive_reason: WriteTrustInactiveReason | null
  max_level: WriteTrustLevel
  auto_all_available: boolean
  session?: WriteTrustSessionState
  models: WriteTrustModel[]
}

export function listSessions(): Promise<ChatSession[]> {
  return apiClient<ChatSession[]>('/chat/sessions')
}

export function createSession(): Promise<ChatSession> {
  return apiClient<ChatSession>('/chat/sessions', { method: 'POST' })
}

export function getMessages(sessionId: string): Promise<ChatMessage[]> {
  return apiClient<ChatMessage[]>(`/chat/sessions/${sessionId}/messages`)
}

export function deleteSession(sessionId: string): Promise<void> {
  return apiClient<void>(`/chat/sessions/${sessionId}`, { method: 'DELETE' })
}

export function getChatPreferences(): Promise<ChatPreferences> {
  return apiClient<ChatPreferences>('/chat/preferences')
}

export function updateChatPreferences(prefs: ChatPreferences): Promise<ChatPreferences> {
  return apiClient<ChatPreferences>('/chat/preferences', {
    method: 'PUT',
    body: prefs,
  })
}

export function confirmChatToolCall(
  sessionId: string,
  payload: { tool_call_id: string; confirmed: boolean },
): Promise<void> {
  return apiClient<void>(`/chat/sessions/${sessionId}/confirm`, {
    method: 'POST',
    body: payload,
  })
}

export function getChatWriteTrust(sessionId?: string): Promise<ChatWriteTrust> {
  const qs = sessionId ? `?session_id=${encodeURIComponent(sessionId)}` : ''
  return apiClient<ChatWriteTrust>(`/chat/write-trust${qs}`)
}

// The level always applies to the user's current chat model; ask removes the
// stored level. auto_single and auto_all need expectedIdentityHash (the
// active_identity_hash the user saw) and auto_all also confirmAutoAll; the
// server rejects the change with model_changed when the active model differs.
// For ask the hash is optional and guards the same way.
export function setChatWriteTrustLevel(level: 'ask', expectedIdentityHash?: string | null): Promise<ChatWriteTrust>
export function setChatWriteTrustLevel(
  level: WriteTrustGrantLevel,
  expectedIdentityHash: string,
  confirmAutoAll?: boolean,
): Promise<ChatWriteTrust>
export function setChatWriteTrustLevel(
  level: WriteTrustLevel,
  expectedIdentityHash?: string | null,
  confirmAutoAll = false,
): Promise<ChatWriteTrust> {
  return apiClient<ChatWriteTrust>('/chat/write-trust', {
    method: 'PUT',
    body: {
      level,
      confirm_auto_all: confirmAutoAll,
      ...(expectedIdentityHash ? { expected_identity_hash: expectedIdentityHash } : {}),
    },
  })
}

export function removeChatWriteTrustModel(identityHash: string): Promise<ChatWriteTrust> {
  return apiClient<ChatWriteTrust>(`/chat/write-trust/models/${encodeURIComponent(identityHash)}`, {
    method: 'DELETE',
  })
}

// Grants (or clears) auto_single for one chat session and the current model.
// A grant needs expectedIdentityHash (the model_identity_hash of the
// confirmation request that offered it); the server rejects it with
// model_changed when the active model differs. A revoke sends no hash and
// does not compare models.
export function setSessionWriteTrust(sessionId: string, autoConfirmSingle: false): Promise<ChatWriteTrust>
export function setSessionWriteTrust(
  sessionId: string,
  autoConfirmSingle: true,
  expectedIdentityHash: string,
): Promise<ChatWriteTrust>
export function setSessionWriteTrust(
  sessionId: string,
  autoConfirmSingle: boolean,
  expectedIdentityHash?: string,
): Promise<ChatWriteTrust> {
  return apiClient<ChatWriteTrust>(`/chat/sessions/${encodeURIComponent(sessionId)}/write-trust`, {
    method: 'PUT',
    body: {
      auto_confirm_single: autoConfirmSingle,
      ...(autoConfirmSingle && expectedIdentityHash ? { expected_identity_hash: expectedIdentityHash } : {}),
    },
  })
}

// Machine codes of the write-trust endpoints.
export const WRITE_TRUST_INSTANCE_LIMIT = 'chat_write_trust.instance_limit'
export const WRITE_TRUST_MODEL_UNAVAILABLE = 'chat_write_trust.model_unavailable'
export const WRITE_TRUST_CONFIRMATION_REQUIRED = 'chat_write_trust.auto_all_confirmation_required'
// The active chat model differs from the one the user saw.
export const WRITE_TRUST_MODEL_CHANGED = 'chat_write_trust.model_changed'

// writeTrustErrorCode returns the machine code of a write-trust API error
// (for example chat_write_trust.instance_limit), or '' for other errors.
export function writeTrustErrorCode(err: unknown): string {
  const code = (err as { json?: { error?: unknown } } | null)?.json?.error
  return typeof code === 'string' && code.startsWith('chat_write_trust.') ? code : ''
}
