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
