import type { AutomationRule } from '@/api/types'

export function makeRule(overrides: Partial<AutomationRule> = {}): AutomationRule {
  return {
    id: 'rule-1',
    user_id: 'user-1',
    name: 'Race tagger',
    is_active: true,
    priority: 0,
    trigger_event: 'on_import',
    stop_on_match: false,
    apply_retroactively: false,
    conditions: [{ field: 'sport_type', op: 'eq', value: 'running' }],
    condition_groups: null,
    actions: [{ action: 'add_tag', params: { tag_id: 'tag-race' } }],
    branches: null,
    times_applied: 0,
    is_system: false,
    system_type: null,
    version: 3,
    updated_at: '2026-06-01T00:00:00Z',
    created_at: '2026-06-01T00:00:00Z',
    ...overrides,
  }
}
