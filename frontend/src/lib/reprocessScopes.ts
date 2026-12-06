import { ANALYSIS_MODULES } from '@/lib/enrichmentModuleCatalog'
import type { Capabilities } from '@/api/routes'
import { featureAvailable, type CapabilityKey } from '@/lib/deploymentCapabilities'
import { i18n } from '@/i18n/i18n'

export type ScopeTuple = readonly [key: string, label: string, description: string | undefined]
const tr = (key: string) => i18n.t(key)

const BASE_SCOPE_KEYS = [
  'streams',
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

function standaloneModules(group: StandaloneGroup) {
  return ANALYSIS_MODULES.flatMap(module =>
    module.reprocess.type === 'standalone' && module.reprocess.group === group
      ? [{ name: module.name, scope: module.reprocess.scope }]
      : [],
  )
}

const METADATA_ANALYSIS_MODULES = standaloneModules('metadata')
const STREAM_ANALYSIS_MODULES = standaloneModules('stream')
const GEO_ANALYSIS_MODULES = standaloneModules('geo')

/** Selectable reprocess scopes with labels in the active language; call per render. */
export function getReprocessScopes(): readonly ScopeTuple[] {
  const base = BASE_SCOPE_KEYS.map(
    key =>
      [key, tr(`reprocessScopes.items.${key}.label`), tr(`reprocessScopes.items.${key}.description`)] as ScopeTuple,
  )
  const analysis = [...METADATA_ANALYSIS_MODULES, ...STREAM_ANALYSIS_MODULES].map(
    module =>
      [
        module.scope,
        tr(`enrichmentStatus.modules.${module.name}.label`),
        tr(`enrichmentStatus.modules.${module.name}.description`),
      ] as ScopeTuple,
  )
  return [...base, ...analysis]
}

export const REPROCESS_SCOPE_KEYS: readonly string[] = [
  ...BASE_SCOPE_KEYS,
  ...METADATA_ANALYSIS_MODULES.map(module => module.scope),
  ...STREAM_ANALYSIS_MODULES.map(module => module.scope),
]

export const GEO_SCOPE_KEYS = GEO_ANALYSIS_MODULES.map(module => module.scope)

export type GeoScopeKey = (typeof GEO_SCOPE_KEYS)[number]

export function getGeoScopeLabels(): Record<GeoScopeKey, string> {
  return Object.fromEntries(
    GEO_ANALYSIS_MODULES.map(module => [module.scope, tr(`enrichmentStatus.modules.${module.name}.label`)]),
  ) as Record<GeoScopeKey, string>
}

export function getGeoScopeDescriptions(): Record<GeoScopeKey, string> {
  return Object.fromEntries(
    GEO_ANALYSIS_MODULES.map(module => [module.scope, tr(`enrichmentStatus.modules.${module.name}.description`)]),
  ) as Record<GeoScopeKey, string>
}

export type ReprocessScopeKey = (typeof REPROCESS_SCOPE_KEYS)[number]
export type AnyReprocessKey = ReprocessScopeKey | GeoScopeKey

export const ALL_REPROCESS_SCOPE_KEYS: readonly AnyReprocessKey[] = [...REPROCESS_SCOPE_KEYS, ...GEO_SCOPE_KEYS]

export const DEFAULT_SCOPES: AnyReprocessKey[] = ['streams', 'sensors', 'metrics', 'details', 'segments', 'auto_title']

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

export function scopeLabel(key: string): string {
  const base = getReprocessScopes().find(([scope]) => scope === key)
  if (base) return base[1]
  return getGeoScopeLabels()[key as GeoScopeKey] ?? tr('reprocessScopes.unknown')
}
