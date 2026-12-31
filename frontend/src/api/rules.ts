import { apiClient } from './client'
import type { AutomationRule, CountingArea } from './types'

export const COMMUTE_MIN_DWELL_S = 1800
export const COMMUTE_RADIUS_M = 200

export async function fetchRules(): Promise<AutomationRule[]> {
  return apiClient<AutomationRule[]>('/automation-rules')
}

export async function createRule(data: Partial<AutomationRule>): Promise<AutomationRule> {
  return apiClient<AutomationRule>('/automation-rules', { method: 'POST', body: data })
}

export async function updateRule(
  id: string,
  data: Partial<AutomationRule> & { version: number },
): Promise<AutomationRule> {
  return apiClient<AutomationRule>(`/automation-rules/${id}`, {
    method: 'PUT',
    body: data,
    headers: { 'If-Match': `"${data.version}"` },
  })
}

export async function deleteRule(id: string): Promise<void> {
  return apiClient(`/automation-rules/${id}`, { method: 'DELETE' })
}

export type ApplyResult = {
  status?: string
  job_id: string | null
  applied?: number
  affected?: number
}

export interface ApplyRuleOptions {
  from?: string
  to?: string
  sport_type?: string
  override_tag_removals?: boolean
  override_manual_values?: boolean
}

export async function applyRules(options?: ApplyRuleOptions): Promise<ApplyResult> {
  const query = applyQuery(options)
  return apiClient(`/automation-rules/apply${query}`, { method: 'POST' })
}

export interface DryRunRuleMatch {
  rule_name: string
  action: string
  suppressed: boolean
  reason?: ComparisonEffectReason
  retracted_field?: string
  area?: CountingArea
  counts?: boolean
}

export interface DryRunSingleMatch {
  started_at?: string
  sport_type?: string
  distance_m?: number
  activity_id: string
  activity_title: string
  rules?: DryRunRuleMatch[]
}

export interface DryRunAllMatch extends DryRunSingleMatch {
  rules: DryRunRuleMatch[]
}

export type ComparisonEffectReason =
  | 'removed_by_user'
  | 'set_by_hand'
  | 'unknown_origin'
  | 'ineligible_sport'
  | 'protected_modifier'
  | 'manual_assignment'
  | 'gear_assigned'
  | 'gear_stored'
  | 'gear_retired'
  | 'gear_unresolved'
  | 'manual_title'
  | 'empty_template'
  | 'description_not_empty'
  | 'external_suppressed'
  | 'source_unavailable'
  | 'unchanged'
  | 'missing_target'
  | 'stop_on_match'
  | 'system_sync'
  | (string & {})

export interface ComparisonState {
  status: 'matched' | 'no_match' | 'skipped' | 'invalid'
  branch_index: number | null
  effects: {
    type: 'action' | 'retraction'
    action: string
    target: string
    counts?: boolean
    executable: boolean
    reason?: ComparisonEffectReason
  }[]
  reasons: string[]
}
export interface RuleComparison {
  added_count: number
  removed_count: number
  changed_count: number
  skipped_count: number
  truncated: boolean
  items: {
    activity_id: string
    rule_id: string
    kind: 'added' | 'removed' | 'changed' | 'skipped'
    before: ComparisonState
    after: ComparisonState
    before_uncertain?: boolean
  }[]
}
export interface DryRunAllResult {
  comparison?: RuleComparison
  matches: DryRunAllMatch[]
  total_matches: number
  truncated: boolean
  scanned_activities?: number
  total_activities?: number
  scan_capped?: boolean
  suppressed_tag_removals_total?: number
  suppressed_tag_removal_activities_total?: number
  kept_manual_values_total?: number
  kept_manual_value_activities_total?: number
}

export interface DryRunSingleResult {
  target?: 'activity' | 'gear'
  definition_digest?: string
  definition?: AutomationRule
  gear_matches?: { gear_id: string; branch_index: number | null; delivery_enabled: boolean }[]
  scanned_gear?: number
  total_gear?: number
  comparison?: RuleComparison
  matches: DryRunSingleMatch[]
  total_matches: number
  truncated: boolean
  scanned_activities?: number
  total_activities?: number
  scan_capped?: boolean
  suppressed_tag_removals_total?: number
  suppressed_tag_removal_activities_total?: number
  kept_manual_values_total?: number
  kept_manual_value_activities_total?: number
}

function applyQuery(options?: ApplyRuleOptions, preview?: { compare: boolean; offset: number }) {
  const params = new URLSearchParams()
  if (preview) {
    params.set('dry_run', 'true')
    params.set('limit', '50')
    params.set('offset', String(preview.offset))
    if (preview.compare) params.set('compare', 'true')
  }
  if (options?.override_tag_removals) params.set('override_tag_removals', 'true')
  if (options?.override_manual_values) params.set('override_manual_values', 'true')
  if (options?.from) params.set('from', options.from)
  if (options?.to) params.set('to', options.to)
  if (options?.sport_type) params.set('sport_type', options.sport_type)
  return params.size ? `?${params}` : ''
}

export async function dryRunAllRules(
  offset = 0,
  options?: ApplyRuleOptions,
  signal?: AbortSignal,
): Promise<DryRunAllResult> {
  return apiClient<DryRunAllResult>(`/automation-rules/apply${applyQuery(options, { compare: true, offset })}`, {
    method: 'POST',
    signal,
  })
}

export async function dryRunSingleRule(
  ruleId: string,
  compare = true,
  offset = 0,
  options?: ApplyRuleOptions,
  signal?: AbortSignal,
): Promise<DryRunSingleResult> {
  return apiClient<DryRunSingleResult>(`/automation-rules/${ruleId}/apply${applyQuery(options, { compare, offset })}`, {
    method: 'POST',
    signal,
  })
}

export async function setGearDelivery(
  ruleId: string,
  body: { enabled: true; definition_digest: string } | { enabled: false },
): Promise<{ delivery_enabled: boolean }> {
  return apiClient(`/automation-rules/${ruleId}/gear-delivery`, { method: 'PUT', body })
}

export async function applySingleRule(ruleId: string, options?: ApplyRuleOptions): Promise<{ job_id: string }> {
  const query = applyQuery(options)
  return apiClient<{ job_id: string }>(`/automation-rules/${ruleId}/apply${query}`, { method: 'POST' })
}

export interface CommuteRuleResult {
  saved: boolean
  applied: boolean
  reason?: 'rule_inactive' | 'unchanged' | 'apply_failed' | 'no_activity'
  rule_id: string
  created: boolean
  message: string
}

export async function createCommuteRule(
  activityId: string,
  dest?: { lat: number; lon: number } | { zoneId: string },
): Promise<CommuteRuleResult> {
  const body: Record<string, unknown> = { activity_id: activityId }
  if (dest && 'zoneId' in dest) {
    body.dest_zone_id = dest.zoneId
  } else if (dest && 'lat' in dest) {
    body.dest_lat = dest.lat
    body.dest_lon = dest.lon
  }
  return apiClient<CommuteRuleResult>('/automation-rules/commute', {
    method: 'POST',
    body,
  })
}

export async function createCommuteRuleFromZones(startZoneId: string, endZoneId: string): Promise<CommuteRuleResult> {
  return apiClient<CommuteRuleResult>('/automation-rules/commute', {
    method: 'POST',
    body: { start_zone_id: startZoneId, end_zone_id: endZoneId },
  })
}
