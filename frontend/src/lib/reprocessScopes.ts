import { ANALYSIS_MODULES } from '@/lib/enrichmentModuleCatalog'
import type { Capabilities } from '@/api/routes'
import { featureAvailable, type CapabilityKey } from '@/lib/deploymentCapabilities'

const BASE_SCOPE_KEYS = [
  'streams',
  'devices',
  'sensors',
  'metrics',
  'details',
  'segments',
  'sport_type',
  'tags',
  'best_efforts',
  'running_form',
] as const

type StandaloneGroup = 'stream' | 'metadata' | 'geo'

function standaloneScopes(group: StandaloneGroup): string[] {
  return ANALYSIS_MODULES.flatMap(module =>
    module.reprocess.type === 'standalone' && module.reprocess.group === group ? [module.reprocess.scope] : [],
  )
}

export const REPROCESS_SCOPE_KEYS: readonly string[] = [
  ...BASE_SCOPE_KEYS,
  ...standaloneScopes('metadata'),
  ...standaloneScopes('stream'),
]

export const GEO_SCOPE_KEYS = standaloneScopes('geo')

export type GeoScopeKey = (typeof GEO_SCOPE_KEYS)[number]

export type ReprocessScopeKey = (typeof REPROCESS_SCOPE_KEYS)[number]
export type AnyReprocessKey = ReprocessScopeKey | GeoScopeKey

export const ALL_REPROCESS_SCOPE_KEYS: readonly AnyReprocessKey[] = [...REPROCESS_SCOPE_KEYS, ...GEO_SCOPE_KEYS]

// Workshop-only scope: runs alone through the value re-check route. It is not a
// reprocess scope, so it stays out of the lists above and toBackendScope never
// sends it to the reprocess route.
export const VALUE_CHECK_SCOPE = 'value_check'
export const WORKSHOP_SCOPE_KEYS: readonly string[] = [VALUE_CHECK_SCOPE]

export const DEFAULT_SCOPES: AnyReprocessKey[] = [
  'streams',
  'devices',
  'sensors',
  'metrics',
  'details',
  'segments',
  'auto_title',
]

export function scopeRequiredCapability(key: string): CapabilityKey | undefined {
  const module = ANALYSIS_MODULES.find(
    item =>
      (item.reprocess.type === 'standalone' || item.reprocess.type === 'coveredBy') && item.reprocess.scope === key,
  )
  return module?.requiresCapability
}

export function scopeAvailable(caps: Capabilities | null | undefined, key: string): boolean {
  const capability = scopeRequiredCapability(key)
  return capability === undefined || featureAvailable(caps, capability)
}

export function availableReprocessScopeKeys(caps: Capabilities | null | undefined): AnyReprocessKey[] {
  return ALL_REPROCESS_SCOPE_KEYS.filter(key => scopeAvailable(caps, key))
}

export function toggleScopeKey(prev: Set<AnyReprocessKey>, key: AnyReprocessKey): Set<AnyReprocessKey> {
  const next = new Set(prev)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  return next
}

export function toBackendScope(sel: Set<AnyReprocessKey>, allowedKeys?: readonly AnyReprocessKey[]): string[] {
  if (!allowedKeys) return [...sel]
  const allowed = new Set(allowedKeys)
  return [...sel].filter(key => allowed.has(key))
}
