import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AutomationRule } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { RuleSummary } from '../Summary'

vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

function makeRule(overrides: Partial<AutomationRule>): AutomationRule {
  return {
    id: 'rule-1',
    user_id: 'user-1',
    name: 'Tag rule',
    is_active: true,
    priority: 0,
    trigger_event: 'on_enrichment_complete',
    stop_on_match: false,
    apply_retroactively: false,
    conditions: [],
    condition_groups: null,
    actions: [],
    branches: null,
    times_applied: 0,
    is_system: false,
    system_type: null,
    version: 3,
    updated_at: '2026-06-01T00:00:00Z',
    created_at: '2026-05-03T00:00:00Z',
    ...overrides,
  }
}

describe('RuleSummary tag UUID resolution', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('resolves has_tag, tags, add_tag, and remove_tag UUIDs case-insensitively with localized system tag names', async () => {
    const commuteId = 'abcd1234-ef56-4111-abcd-1234567890ef'
    const customId = 'beef5678-cafe-4222-8222-abcdefabcdef'
    const tags = [
      { id: '', name: 'EmptyOrphan', is_system: false, system_code: null },
      { id: commuteId, name: 'Pendeln', is_system: true, system_code: 'is_commute' },
      { id: customId, name: 'Gravel Club', is_system: false, system_code: null },
    ]
    const rule = makeRule({
      condition_groups: [
        {
          logic: 'and',
          conditions: [
            { field: 'has_tag', op: 'eq', value: commuteId.toUpperCase() },
            { field: 'tags', op: 'contains', value: customId.toUpperCase() },
          ],
        },
      ],
      actions: [
        { action: 'add_tag', params: { tag_id: customId.toUpperCase() } },
        { action: 'remove_tag', params: { tag_id: commuteId.toUpperCase() } },
      ],
    })

    const { rerender } = render(<RuleSummary rule={rule} tags={tags} />)
    expect(screen.getByText(/Tag = "Commute" AND Tags contains "Gravel Club"/)).toBeInTheDocument()
    expect(screen.getByText(/THEN Tag\("Gravel Club"\), Remove tag\("Commute"\)/)).toBeInTheDocument()

    await i18n.changeLanguage('de')
    rerender(<RuleSummary rule={rule} tags={tags} />)
    expect(screen.getByText(/Tag = "Pendeln" UND Tags enthält "Gravel Club"/)).toBeInTheDocument()
    expect(screen.getByText(/DANN Tag\("Gravel Club"\), Tag entfernen\("Pendeln"\)/)).toBeInTheDocument()
  })

  it('shows localized unknownTag only after tags are loaded', async () => {
    const missingId = 'dead0000-beef-4999-8999-99999999999f'
    const rule = makeRule({
      condition_groups: [
        {
          logic: 'and',
          conditions: [{ field: 'has_tag', op: 'eq', value: missingId.toUpperCase() }],
        },
      ],
      actions: [{ action: 'add_tag', params: { tag_id: missingId.toUpperCase() } }],
    })

    const { rerender } = render(<RuleSummary rule={rule} tags={undefined} />)
    expect(screen.queryByText(/tag not found/)).not.toBeInTheDocument()

    rerender(<RuleSummary rule={rule} tags={[]} />)
    expect(screen.getByText(/Tag = tag not found/)).toBeInTheDocument()
    expect(screen.getByText(/THEN Tag\(tag not found\)/)).toBeInTheDocument()

    await i18n.changeLanguage('de')
    rerender(<RuleSummary rule={rule} tags={[]} />)
    expect(screen.getByText(/Tag = Tag nicht gefunden/)).toBeInTheDocument()
    expect(screen.getByText(/DANN Tag\(Tag nicht gefunden\)/)).toBeInTheDocument()
  })
})
