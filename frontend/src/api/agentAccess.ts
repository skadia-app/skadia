import { apiClient } from './client'

/** What a scope controls: a data area, an option that refines an area, or a right without data of its own. */
type ReadScopeKind = 'area' | 'option' | 'right'

export interface CatalogReadScope {
  id: string
  kind: ReadScopeKind
  /** The area an option refines. */
  parent?: string
  default: boolean
  available: boolean
  required_capability?: string
}

export interface CatalogWriteTool {
  name: string
  /** The area the tool is listed under. */
  area: string
  /** Every area that must be readable for the tool to work. */
  requires_areas: string[]
  destructive: boolean
  available: boolean
  required_capabilities?: string[]
}

export interface AgentRightsCatalog {
  read_scopes: CatalogReadScope[]
  write_tools: CatalogWriteTool[]
}

export interface AgentRights {
  read_scopes: string[]
  write_enabled: boolean
  allowed_write_tools: string[]
}

export interface AgentAccess extends AgentRights {
  kind: 'assistant'
}

export function getAgentRightsCatalog(): Promise<AgentRightsCatalog> {
  return apiClient<AgentRightsCatalog>('/agent/rights-catalog')
}

export function getAssistantAccess(): Promise<AgentAccess> {
  return apiClient<AgentAccess>('/agent/accesses/assistant')
}

export function updateAssistantAccess(rights: AgentRights): Promise<AgentAccess> {
  return apiClient<AgentAccess>('/agent/accesses/assistant', { method: 'PUT', body: rights })
}

/** Access of an agent program outside Skadia, with a key of its own. */
export interface ExternalAccess {
  id: string
  name: string
  read_scopes: string[]
  /** State of the current key; an expired or revoked one is replaced with a new key. */
  status: 'active' | 'expired' | 'revoked'
  /** Empty when the access has no key at all. */
  key_prefix: string
  created_at: string
  key_created_at: string | null
  /** `null`: the key does not expire. */
  expires_at: string | null
  /** `null`: the key was never used. */
  last_used_at: string | null
}

export interface ExternalAccessList {
  accesses: ExternalAccess[]
  max_accesses: number
  api_keys_enabled: boolean
}

export interface ExternalAccessSettings {
  name: string
  read_scopes: string[]
}

/** Lifetime of a new key; `null` for a key without expiry. */
export interface ExternalKeyLifetime {
  expires_in_days: number | null
}

/** The only response that contains the plain key. */
export interface IssuedExternalAccess {
  access: ExternalAccess
  key: string
}

const externalAccessPath = (id: string) => `/agent/accesses/${encodeURIComponent(id)}`

export function getExternalAccesses(): Promise<ExternalAccessList> {
  return apiClient<ExternalAccessList>('/agent/accesses')
}

// A 401 comes before anything is stored, so both POST calls may repeat after a token refresh.
export function createExternalAccess(
  settings: ExternalAccessSettings & ExternalKeyLifetime,
): Promise<IssuedExternalAccess> {
  return apiClient<IssuedExternalAccess>('/agent/accesses', { method: 'POST', body: settings, retryAfterRefresh: true })
}

export function updateExternalAccess(id: string, settings: ExternalAccessSettings): Promise<ExternalAccess> {
  return apiClient<ExternalAccess>(externalAccessPath(id), { method: 'PUT', body: settings })
}

export function renewExternalAccessKey(id: string, lifetime: ExternalKeyLifetime): Promise<IssuedExternalAccess> {
  return apiClient<IssuedExternalAccess>(`${externalAccessPath(id)}/key`, {
    method: 'POST',
    body: lifetime,
    retryAfterRefresh: true,
  })
}

export function endExternalAccess(id: string): Promise<void> {
  return apiClient<void>(externalAccessPath(id), { method: 'DELETE' })
}
