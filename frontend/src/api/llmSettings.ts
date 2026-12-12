import type { WriteTrustLevel } from '@/api/chat'
import { apiClient, apiResponse } from '@/api/client'
import { authSession } from '@/lib/authSession'

export type ReasoningEffort = 'low' | 'medium' | 'high' | null

export type LLMBackendType = 'ollama' | 'llama_server' | 'openai' | 'anthropic' | 'disabled'

export interface LLMSystemConfig {
  role: string
  revision: string
  eval_case_count: number
  reasoning_effort?: ReasoningEffort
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

export interface LLMEvalProgress {
  type: 'progress'
  role: string
  case_id: string
  finished: number
  total: number
  attempts: number
  phase: 'waiting' | 'running' | 'checked'
}

export type LLMEvalResult = {
  reasoning_effort_omitted?: boolean
  failed_cases?: string[]
} & (
  | { status: 'passed' | 'failed'; completed: true }
  | { status: 'interrupted'; completed: false; code: string; retry_after_s?: number }
)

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
    revision: string
    reasoning_effort: ReasoningEffort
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
    retryAfterRefresh: false,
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

const MAX_EVAL_LINE_BYTES = 256 * 1024

function validCount(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}

function invalidResponse(): never {
  throw new Error('Invalid evaluation response')
}

// Keep only the fields needed for display. Older APIs may include free-form
// provider errors, even in a nominally complete HTTP 200 response.
function evaluationResult(report: Record<string, unknown>): LLMEvalResult {
  if (!report || report.error) invalidResponse()
  const { status, completed, code, retry_after_s, reasoning_effort_omitted } = report
  const omitted = reasoning_effort_omitted === true
  if (status === 'interrupted' && completed === false && typeof code === 'string') {
    return {
      status,
      completed,
      code,
      retry_after_s: validCount(retry_after_s) ? retry_after_s : undefined,
      reasoning_effort_omitted: omitted,
    }
  }
  if ((status !== 'passed' && status !== 'failed') || completed !== true || code) invalidResponse()
  const { cases, suite_case_count } = report
  if (
    !validCount(suite_case_count) ||
    suite_case_count === 0 ||
    !Array.isArray(cases) ||
    cases.length !== suite_case_count ||
    cases.some(
      item =>
        typeof item?.passed !== 'boolean' ||
        typeof item.id !== 'string' ||
        !item.id ||
        (item.failures?.length && item.passed),
    ) ||
    cases.every(item => item.passed) !== (status === 'passed') ||
    new Set(cases.map(item => item.id)).size !== cases.length
  ) {
    invalidResponse()
  }
  return {
    status,
    completed,
    reasoning_effort_omitted: omitted,
    failed_cases: cases.filter(item => !item.passed).map(item => item.id),
  }
}

interface EvalRequest {
  revision: string
  rpm: number
  model_name?: string
  signal: AbortSignal
  onProgress: (progress: LLMEvalProgress) => void
}

export async function runLLMEval(
  role: string,
  { signal: caller, onProgress, ...body }: EvalRequest,
): Promise<LLMEvalResult> {
  const signal = AbortSignal.any([caller, authSession.streams.signal])
  signal.throwIfAborted()
  const response = await apiResponse(`/admin/llm-config/${role}/eval`, {
    method: 'POST',
    headers: { Accept: 'application/x-ndjson' },
    signal,
    body,
  })
  const reader = response.body?.getReader()
  if (!reader) invalidResponse()
  const abort = () => {
    void reader.cancel().catch(() => {})
  }
  signal.addEventListener('abort', abort, { once: true })
  const legacy = response.headers.get('content-type')?.split(';')[0].trim() === 'application/json'
  const line = new Uint8Array(MAX_EVAL_LINE_BYTES)
  const decode = new TextDecoder('utf-8', { fatal: true })
  let length = 0
  let result: LLMEvalResult | undefined
  let previous: LLMEvalProgress | undefined
  const consumeLine = () => {
    const text = decode.decode(line.subarray(0, length)).trim()
    length = 0
    if (!text) return
    if (result) invalidResponse()
    const event = JSON.parse(text)
    if (legacy || event?.type === 'result') {
      const report = legacy ? event : event.report
      result = evaluationResult(report)
      if (result.completed && previous && report.suite_case_count !== previous.total) invalidResponse()
      return
    }
    if (
      event?.type !== 'progress' ||
      event.role !== role ||
      !['waiting', 'running', 'checked'].includes(event.phase) ||
      typeof event.case_id !== 'string' ||
      !event.case_id ||
      !validCount(event.finished) ||
      !validCount(event.total) ||
      !event.total ||
      event.finished > event.total ||
      !validCount(event.attempts) ||
      event.attempts > 3 * event.total ||
      (previous &&
        (event.total !== previous.total || event.attempts < previous.attempts || event.finished < previous.finished))
    ) {
      invalidResponse()
    }
    previous = event
    onProgress(event)
  }
  try {
    while (true) {
      signal.throwIfAborted()
      const { value, done } = await reader.read()
      signal.throwIfAborted()
      if (done) break
      let start = 0
      while (start < value.length) {
        const newline = value.indexOf(10, start)
        const end = newline === -1 ? value.length : newline
        if (length + end - start > MAX_EVAL_LINE_BYTES) invalidResponse()
        line.set(value.subarray(start, end), length)
        length += end - start
        if (newline !== -1) consumeLine()
        start = end + 1
      }
    }
    if (length && !legacy) invalidResponse()
    if (length) consumeLine()
    if (!result) invalidResponse()
    return result
  } finally {
    signal.removeEventListener('abort', abort)
    abort()
    reader.releaseLock()
  }
}

export async function deleteLLMModelEval(role: string, modelName: string, revision: string): Promise<void> {
  const qs = new URLSearchParams({ model_name: modelName, revision }).toString()
  return apiClient<void>(`/admin/llm-config/${role}/model-evals?${qs}`, {
    method: 'DELETE',
    retryAfterRefresh: false,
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

export async function waiveLLMEval(role: string, adminReason: string, revision: string): Promise<void> {
  return apiClient<void>(`/admin/llm-config/${role}/eval-waiver`, {
    method: 'PATCH',
    body: { admin_reason: adminReason, revision },
  })
}
