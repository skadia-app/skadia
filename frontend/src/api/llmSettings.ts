import type { WriteTrustLevel } from '@/api/chat'
import { apiClient } from '@/api/client'

export type LLMBackendType = 'ollama' | 'llama_server' | 'openai' | 'anthropic' | 'disabled'

export interface LLMSystemConfig {
  role: string
  backend_type: LLMBackendType
  api_base?: string
  model_name?: string
  context_window?: number | null
  has_api_key: boolean
  enabled: boolean
  capability_flags: string[]
  eval_status: 'untested' | 'passed' | 'failed' | 'waived'
  eval_report: Record<string, unknown>
  approved_override_models?: string[]
  updated_at: string
}

export interface UserLLMRoleOption {
  role: string
  default_model: string
  selected_model?: string | null
  selected_model_valid: boolean
  approved_models: string[]
}

export interface LLMModelInfo {
  name: string
  display_name?: string
  owned_by?: string
  modified_at?: string
  size?: number
}

export type OllamaModel = LLMModelInfo

export interface LLMTestResult {
  success: boolean
  message: string
  message_code?: string
  warning?: string
  warning_code?: string
  latency_ms?: number
}

export interface LLMEvalResult {
  status: 'untested' | 'passed' | 'failed' | 'waived'
  completed?: boolean
  error?: string
  failed_cases?: string[]
}

export type LLMAPIKeyState = 'unchanged' | 'set' | 'clear'

export interface LLMSaveResult {
  status: 'saved'
  warning?: string
}

export interface WriteTrustLimit {
  // Highest write-trust level users of this instance may choose.
  max_auto_confirm_level: WriteTrustLevel
  default_level: WriteTrustLevel
}

export async function fetchWriteTrustLimit(): Promise<WriteTrustLimit> {
  return apiClient<WriteTrustLimit>('/admin/llm-config/max-auto-confirm-level')
}

export async function saveWriteTrustLimit(level: WriteTrustLevel): Promise<WriteTrustLimit> {
  return apiClient<WriteTrustLimit>('/admin/llm-config/max-auto-confirm-level', {
    method: 'PUT',
    body: { max_auto_confirm_level: level },
  })
}

export async function fetchLLMConfig(): Promise<LLMSystemConfig[]> {
  return apiClient<LLMSystemConfig[]>('/admin/llm-config')
}

export async function saveLLMRole(
  role: string,
  update: {
    backend_type: string
    api_base?: string
    model_name?: string
    context_window?: number | null
    api_key?: string
    api_key_state: LLMAPIKeyState
    enabled: boolean
  },
): Promise<LLMSaveResult> {
  return apiClient<LLMSaveResult>(`/admin/llm-config/${role}`, {
    method: 'PUT',
    body: update,
  })
}

export async function fetchLLMModels(params: {
  role?: string
  backend_type: string
  api_base: string
  api_key?: string
}): Promise<LLMModelInfo[]> {
  return apiClient<LLMModelInfo[]>('/admin/llm-config/models', {
    method: 'POST',
    body: params,
  })
}

export async function fetchOllamaModels(apiBase: string): Promise<OllamaModel[]> {
  try {
    return await fetchLLMModels({ backend_type: 'ollama', api_base: apiBase })
  } catch {
    return []
  }
}

export async function testLLMConnection(params: {
  role?: string
  backend_type: string
  api_base: string
  model_name: string
  api_key?: string
}): Promise<LLMTestResult> {
  return apiClient<LLMTestResult>('/admin/llm-config/test', {
    method: 'POST',
    body: params,
  })
}

export async function runLLMEval(role: string, modelName?: string): Promise<LLMEvalResult> {
  const trimmed = modelName?.trim()
  return apiClient<LLMEvalResult>(`/admin/llm-config/${role}/eval?flush=1`, {
    method: 'POST',
    ...(trimmed ? { body: { model_name: trimmed } } : {}),
  })
}

export async function deleteLLMModelEval(role: string, modelName: string): Promise<void> {
  const qs = new URLSearchParams({ model_name: modelName }).toString()
  return apiClient<void>(`/admin/llm-config/${role}/model-evals?${qs}`, {
    method: 'DELETE',
  })
}

export async function fetchUserLLMOptions(): Promise<UserLLMRoleOption[]> {
  return apiClient<UserLLMRoleOption[]>('/user/llm-config/options')
}

export async function saveUserLLMConfig(role: string, modelName: string | null): Promise<{ status: string }> {
  return apiClient<{ status: string }>('/user/llm-config', {
    method: 'PATCH',
    body: { role, model_name: modelName },
  })
}

export async function waiveLLMEval(role: string, adminReason: string): Promise<void> {
  return apiClient<void>(`/admin/llm-config/${role}/eval-waiver`, {
    method: 'PATCH',
    body: { admin_reason: adminReason },
  })
}
