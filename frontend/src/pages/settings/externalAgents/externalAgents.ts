import type { TFunction } from 'i18next'
import { useQuery } from '@tanstack/react-query'
import { type CatalogReadScope, type ExternalWriteArea, getExternalAccesses } from '@/api/agentAccess'
import { API_BASE, ApiError } from '@/api/client'

export const EXTERNAL_AGENTS_KEY = 'components.externalAgents'

export const EXTERNAL_ACCESSES_KEY = ['agent-access', 'external'] as const

/** The accesses that have not ended. */
export function useExternalAccesses() {
  return useQuery({ queryKey: EXTERNAL_ACCESSES_KEY, queryFn: getExternalAccesses })
}

/**
 * Scopes a new access starts with. Everything else is off until the user switches it on: health, document text and
 * free queries on purpose, and any scope a later server adds.
 */
const PRESELECTED_SCOPES: ReadonlySet<string> = new Set([
  'activities',
  'gear',
  'documents',
  'photos',
  'planning',
  'routes',
  'tags',
])

export function defaultReadScopes(scopes: CatalogReadScope[]): string[] {
  return scopes.filter(scope => scope.available && PRESELECTED_SCOPES.has(scope.id)).map(({ id }) => id)
}

/** Address agent programs connect to: this installation as the user reaches it. */
export function mcpAddress(): string {
  return new URL(`${API_BASE}/mcp`, window.location.origin).href
}

export function mcpConfiguration(address: string, key: string): string {
  const server = { type: 'http', url: address, headers: { Authorization: `Bearer ${key}` } }
  return JSON.stringify({ mcpServers: { skadia: server } }, null, 2)
}

const ERROR_CODES: ReadonlySet<string> = new Set([
  'invalid_name',
  'invalid_read_scopes',
  'invalid_write_scopes',
  'invalid_expiry',
  'session_expired',
  'api_keys_disabled',
  'access_not_found',
  'max_accesses_reached',
  'feature_unavailable',
  'access_changed',
])

/** Without an answer of the server it is open whether the request took effect. */
export function answerMissing(error: unknown): boolean {
  return !(error instanceof ApiError) || error.status === 502 || error.status === 504
}

/** `issuing`: the request creates a key that only its answer contains. */
export function externalAccessError(error: unknown, t: TFunction, issuing?: 'create' | 'renew'): string {
  if (issuing && answerMissing(error)) return t(`${EXTERNAL_AGENTS_KEY}.errors.noAnswer.${issuing}`)
  const code = error instanceof ApiError ? error.json?.code : undefined
  if (typeof code === 'string' && ERROR_CODES.has(code)) return t(`${EXTERNAL_AGENTS_KEY}.errors.${code}`)
  if (error instanceof ApiError && error.status === 429) return t(`${EXTERNAL_AGENTS_KEY}.errors.too_many_requests`)
  if (error instanceof ApiError && error.status === 401) return t(`${EXTERNAL_AGENTS_KEY}.errors.session_expired`)
  return t(`${EXTERNAL_AGENTS_KEY}.errors.other`)
}

/** Whether a program can change anything in the area at present. */
export function offersChanges(areas: ExternalWriteArea[], id: string): boolean {
  return areas.find(area => area.id === id)?.tools.some(tool => tool.available) ?? false
}
