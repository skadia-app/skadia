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

export interface PersistedToolCall {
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

export interface PersistedConfirmation {
  tool_call_id: string
  tool: string
  summary: string
  summary_params?: Record<string, string | number>
  preview?: unknown
  expires_at_iso?: string
  status: 'confirmed' | 'declined' | 'expired'
  reason?: string
}

export interface PersistedChatMetadata {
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
