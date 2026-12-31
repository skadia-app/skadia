import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRule } from './previewFixtures'
import { RulePreview } from '../Preview'
import { applyRules, applySingleRule, dryRunAllRules, dryRunSingleRule, type DryRunAllMatch } from '@/api/rules'
import { fetchTags, type Tag } from '@/api/tags'
import type { AutomationRule } from '@/api/types'
import { i18n } from '@/i18n/i18n'

const userPrefs = vi.hoisted(() => ({ locale: 'en', units: 'metric' as 'metric' | 'imperial' }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
  useCurrentUserId: () => 'user-1',
}))

vi.mock('@/api/rules', () => ({
  applyRules: vi.fn(),
  applySingleRule: vi.fn(),
  dryRunAllRules: vi.fn(),
  dryRunSingleRule: vi.fn(),
  setGearDelivery: vi.fn(),
}))

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(),
}))

function makeTag(overrides: Partial<Tag> = {}): Tag {
  return {
    id: 'tag-1',
    name: 'Custom',
    color: '#F97316',
    text_color: '#ffffff',
    category: 'user',
    description: '',
    is_system: false,
    system_code: null,
    is_auto: false,
    conditions: null,
    conditions_logic: 'and',
    activity_count: 1,
    created_at: '2026-06-01T00:00:00Z',
    ...overrides,
  }
}

function renderPreview(selected: string, rules: AutomationRule[] = [makeRule()], onApplied = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <RulePreview selected={selected} rules={rules} onClose={vi.fn()} onApplied={onApplied} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('RulePreview', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    userPrefs.locale = 'en'
    await i18n.changeLanguage('en')
    vi.mocked(fetchTags).mockResolvedValue([
      makeTag({ id: 'tag-race', name: 'Wettkampf', is_system: true, system_code: 'race' }),
      makeTag({ id: 'tag-lift', name: 'Lift', is_system: false, system_code: null }),
    ])
  })

  it.each([
    [1, '1 activity in the preview.'],
    [2, '2 activities in the preview.'],
  ] as const)('counts %i diagnostic-only activities without promising changes', async (count, summary) => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: Array.from({ length: count }, (_, index) => ({
        activity_id: `act-${index}`,
        activity_title: `Morning Run ${index + 1}`,
        rules: [
          {
            rule_name: 'Race tagger',
            action: 'add_tag: Race',
            suppressed: true,
            reason: 'removed_by_user' as const,
          },
        ],
      })),
      total_matches: count,
      truncated: false,
      suppressed_tag_removals_total: count,
      suppressed_tag_removal_activities_total: count,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 0,
        truncated: false,
        items: [],
      },
    })

    renderPreview('all')

    expect(await screen.findAllByRole('link', { name: /^Morning Run / })).toHaveLength(count)
    expect(screen.getAllByText('Manually removed')).toHaveLength(count)
    expect(screen.queryByText(/activit(?:y|ies) would be affected/)).not.toBeInTheDocument()
    expect(screen.getByText(summary)).toBeInTheDocument()
  })

  it.each(['all', 'rule-1'])('shows opposite branches for the same area in preview %s', async selected => {
    const rule = makeRule({
      name: 'Load',
      branches: [
        {
          type: 'if',
          condition_groups: [{ logic: 'and', conditions: [{ field: 'sport_type', op: 'eq', value: 'running' }] }],
          actions: [{ action: 'set_counting', params: { areas: ['load'], counts: true } }],
        },
        {
          type: 'else',
          condition_groups: [],
          actions: [{ action: 'set_counting', params: { areas: ['load'], counts: false } }],
        },
      ],
    })
    const result = {
      matches: [true, false].map<DryRunAllMatch>((counts, index) => ({
        activity_id: `act-${index}`,
        activity_title: `Activity ${index}`,
        rules: [{ rule_name: rule.name, action: 'set_counting', area: 'load', counts, suppressed: false }],
      })),
      total_matches: 2,
      truncated: false,
    }
    if (selected === 'all') vi.mocked(dryRunAllRules).mockResolvedValueOnce(result)
    else vi.mocked(dryRunSingleRule).mockResolvedValueOnce(result)
    renderPreview(selected, [rule])
    const area = i18n.t('counting.areas.load.label')
    const hits = await screen.findAllByText(/^Load →/)
    expect(hits[0]).toHaveTextContent(`${i18n.t('counting.rule.counts')} · ${area}`)
    expect(hits[1]).toHaveTextContent(`${i18n.t('counting.rule.excluded')} · ${area}`)
  })

  it('identifies each area in legacy and current effects, including suppressed changes and retractions', async () => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [
        {
          activity_id: 'act-1',
          activity_title: 'Morning Run',
          rules: [
            { rule_name: 'Load', action: 'set_field', area: 'load', suppressed: false },
            {
              rule_name: 'Map',
              action: 'set_counting',
              area: 'heatmap',
              counts: true,
              suppressed: true,
              reason: 'protected_modifier',
            },
            {
              rule_name: 'Mileage',
              action: 'set_counting',
              area: 'gear',
              counts: true,
              retracted_field: 'exclude_from_gear',
              suppressed: false,
            },
          ],
        },
      ],
      total_matches: 1,
      truncated: false,
      comparison: {
        added_count: 1,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 0,
        truncated: false,
        items: [
          {
            activity_id: 'act-1',
            rule_id: 'rule-1',
            kind: 'added',
            before: { status: 'no_match', branch_index: null, effects: [], reasons: [] },
            after: {
              status: 'matched',
              branch_index: null,
              reasons: [],
              effects: [
                {
                  type: 'action',
                  action: 'set_field',
                  target: 'exclude_from_records',
                  counts: false,
                  executable: true,
                },
              ],
            },
          },
        ],
      },
    })
    renderPreview('all')
    const action = i18n.t('automationRules.summary.actions.set_counting')
    expect(await screen.findByText(`Load → ${action} · ${i18n.t('counting.areas.load.label')}`)).toBeInTheDocument()
    const counts = i18n.t('counting.rule.counts')
    expect(screen.getByText(/^Map →/)).toHaveTextContent(`${counts} · ${i18n.t('counting.areas.heatmap.label')}`)
    expect(screen.getByText(/^Map →/)).toHaveTextContent(i18n.t('automationRules.reasons.protected_modifier'))
    expect(screen.getByText(/^Mileage → Undo/)).toHaveTextContent(`${counts} · ${i18n.t('counting.areas.gear.label')}`)
    expect(screen.getByRole('article')).toHaveTextContent(
      `${i18n.t('counting.rule.excluded')} · ${i18n.t('counting.areas.records.label')}`,
    )
  })

  it('names the field reset by a system rule even without a comparison difference', async () => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [
        {
          activity_id: 'act-1',
          activity_title: 'Morning Run',
          rules: [
            { rule_name: 'Loop detector', action: 'set_field', retracted_field: 'is_round_trip', suppressed: false },
          ],
        },
      ],
      total_matches: 1,
      truncated: false,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 0,
        truncated: false,
        items: [],
      },
    })

    renderPreview('all')

    expect(await screen.findByText('Loop detector → Undo: Round trip')).toBeInTheDocument()
  })

  it('displays authoritative suppressed tag removal totals even when comparison items are empty or paginated', async () => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [],
      total_matches: 120,
      truncated: true,
      suppressed_tag_removals_total: 14,
      suppressed_tag_removal_activities_total: 9,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 0,
        truncated: false,
        items: [],
      },
    })

    renderPreview('all')

    expect(
      await screen.findByText(
        /14 tag assignments across the checked activities are skipped because the tag was manually removed\./,
      ),
    ).toBeInTheDocument()
    expect(screen.getByText(/9 activities affected\./)).toBeInTheDocument()
  })

  it('falls back to comparison items only when authoritative suppressed totals are absent on legacy payloads', async () => {
    const emptyState = { status: 'matched' as const, branch_index: 0, effects: [], reasons: [] }
    vi.mocked(dryRunSingleRule).mockResolvedValueOnce({
      matches: [],
      total_matches: 1,
      truncated: false,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 1,
        truncated: false,
        items: [
          {
            activity_id: 'act-1',
            rule_id: 'rule-1',
            kind: 'skipped',
            before: emptyState,
            after: {
              ...emptyState,
              effects: [
                {
                  type: 'action',
                  action: 'add_tag',
                  target: 'tag',
                  executable: false,
                  reason: 'removed_by_user',
                },
              ],
            },
          },
        ],
      },
    })

    renderPreview('rule-1')

    expect(
      await screen.findByText(
        '1 tag assignment across the checked activities is skipped because the tag was manually removed.',
      ),
    ).toBeInTheDocument()
  })

  it('passes override_tag_removals to both dry-run preview and apply calls when checked', async () => {
    const emptyComparison = {
      added_count: 1,
      removed_count: 0,
      changed_count: 0,
      skipped_count: 0,
      truncated: false,
      items: [],
    }
    vi.mocked(dryRunSingleRule)
      .mockResolvedValueOnce({
        matches: [],
        total_matches: 1,
        truncated: true,
        suppressed_tag_removals_total: 3,
        suppressed_tag_removal_activities_total: 2,
        comparison: { ...emptyComparison, truncated: true },
      })
      .mockResolvedValueOnce({
        matches: [],
        total_matches: 1,
        truncated: false,
        suppressed_tag_removals_total: 3,
        suppressed_tag_removal_activities_total: 2,
        comparison: { ...emptyComparison, truncated: false },
      })
      .mockResolvedValueOnce({
        matches: [],
        total_matches: 2,
        truncated: false,
        suppressed_tag_removals_total: 0,
        suppressed_tag_removal_activities_total: 0,
        comparison: emptyComparison,
      })
    vi.mocked(applySingleRule).mockResolvedValueOnce({ job_id: 'job-1' })

    const onApplied = vi.fn()
    renderPreview('rule-1', [makeRule()], onApplied)

    expect(await screen.findByText(/3 tag assignments across the checked activities/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    await waitFor(() =>
      expect(dryRunSingleRule).toHaveBeenLastCalledWith('rule-1', true, 50, undefined, expect.any(AbortSignal)),
    )

    const checkbox = screen.getByRole('checkbox', { name: /Override manual tag removals/ })
    fireEvent.click(checkbox)

    await waitFor(() =>
      expect(dryRunSingleRule).toHaveBeenLastCalledWith(
        'rule-1',
        true,
        0,
        { override_tag_removals: true },
        expect.any(AbortSignal),
      ),
    )
    expect(screen.queryByText(/tag assignments across the checked activities/)).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Apply now' }))

    await waitFor(() => expect(applySingleRule).toHaveBeenCalledWith('rule-1', { override_tag_removals: true }))
    expect(onApplied).toHaveBeenCalledWith({ job_id: 'job-1' })
  })

  it('passes override_tag_removals to applyRules in all-rules preview', async () => {
    vi.mocked(dryRunAllRules)
      .mockResolvedValueOnce({
        matches: [],
        total_matches: 0,
        truncated: false,
        suppressed_tag_removals_total: 0,
        suppressed_tag_removal_activities_total: 0,
        comparison: {
          added_count: 0,
          removed_count: 0,
          changed_count: 0,
          skipped_count: 0,
          truncated: false,
          items: [],
        },
      })
      .mockResolvedValueOnce({
        matches: [],
        total_matches: 0,
        truncated: false,
        suppressed_tag_removals_total: 0,
        suppressed_tag_removal_activities_total: 0,
        comparison: {
          added_count: 0,
          removed_count: 0,
          changed_count: 0,
          skipped_count: 0,
          truncated: false,
          items: [],
        },
      })
    vi.mocked(applyRules).mockResolvedValueOnce({ job_id: 'job-all' })

    renderPreview('all')

    const checkbox = await screen.findByRole('checkbox', { name: /Override manual tag removals/ })
    fireEvent.click(checkbox)
    await waitFor(() =>
      expect(dryRunAllRules).toHaveBeenLastCalledWith(0, { override_tag_removals: true }, expect.any(AbortSignal)),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Apply now' }))
    await waitFor(() => expect(applyRules).toHaveBeenCalledWith({ override_tag_removals: true }))
  })

  it('keeps values set by hand unless their own option is chosen', async () => {
    const skipped = (reason: string) => ({
      type: 'action' as const,
      action: 'set_visibility',
      target: 'visibility',
      executable: false,
      reason,
    })
    const state = {
      status: 'matched' as const,
      branch_index: null,
      reasons: [],
    }
    const response = {
      matches: [],
      total_matches: 0,
      truncated: false,
      suppressed_tag_removals_total: 0,
      suppressed_tag_removal_activities_total: 0,
      comparison: { added_count: 0, removed_count: 0, changed_count: 0, skipped_count: 0, truncated: false, items: [] },
    }
    vi.mocked(dryRunAllRules)
      .mockResolvedValue(response)
      .mockResolvedValueOnce({
        ...response,
        kept_manual_values_total: 3,
        kept_manual_value_activities_total: 2,
        comparison: {
          ...response.comparison,
          items: [
            {
              activity_id: 'activity-1',
              rule_id: 'rule-1',
              kind: 'skipped',
              before: { ...state, effects: [] },
              after: {
                ...state,
                effects: [skipped('set_by_hand'), skipped('unknown_origin')],
              },
            },
          ],
        },
      })
    vi.mocked(applyRules).mockResolvedValue({ job_id: 'job-2' })
    renderPreview('all')

    const notice = /3 changes across the checked activities are skipped.*2 activities affected/
    expect(await screen.findByText(notice)).toBeInTheDocument()
    expect(screen.getByText(/Set by hand$/)).toHaveClass('text-amber-700')
    expect(screen.getByText(/Origin unknown, may be set by hand$/)).toHaveClass('text-amber-700')
    expect(screen.getByText(/Values set by hand are kept\./)).toBeInTheDocument()
    const values = screen.getByRole('checkbox', {
      name: /Override values set by hand/,
    })
    const tags = screen.getByRole('checkbox', {
      name: /Override manual tag removals/,
    })
    expect(values).not.toBeChecked()

    fireEvent.click(values)
    await waitFor(() =>
      expect(dryRunAllRules).toHaveBeenLastCalledWith(0, { override_manual_values: true }, expect.any(AbortSignal)),
    )
    expect(tags).not.toBeChecked()
    expect(screen.queryByText(notice)).not.toBeInTheDocument()
    expect(await screen.findByText(/Values set by hand are replaced\./)).toBeInTheDocument()

    fireEvent.click(tags)
    const both = { override_tag_removals: true, override_manual_values: true }
    await waitFor(() => expect(dryRunAllRules).toHaveBeenLastCalledWith(0, both, expect.any(AbortSignal)))
    const apply = await screen.findByRole('button', { name: 'Apply now' })
    await waitFor(() => expect(apply).toBeEnabled())
    fireEvent.click(apply)
    await waitFor(() => expect(applyRules).toHaveBeenCalledWith(both))
  })

  it.each(['all', 'rule-1'])('restarts pagination and applies the previewed range and sport for %s', async selected => {
    const response = {
      matches: [],
      total_matches: 55,
      truncated: true,
      scanned_activities: 80,
      total_activities: 80,
      comparison: { added_count: 0, removed_count: 0, changed_count: 0, skipped_count: 0, truncated: false, items: [] },
    }
    vi.mocked(dryRunAllRules).mockResolvedValue(response)
    vi.mocked(dryRunSingleRule).mockResolvedValue(response)
    vi.mocked(applyRules).mockResolvedValue({ job_id: 'job' })
    vi.mocked(applySingleRule).mockResolvedValue({ job_id: 'job' })
    renderPreview(selected)
    fireEvent.click(await screen.findByRole('button', { name: 'Next' }))
    expect(await screen.findByRole('button', { name: 'Back' })).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('From (UTC)'), { target: { value: '2026-03-08' } })
    expect(screen.queryByRole('button', { name: 'Back' })).not.toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('To (UTC)'), { target: { value: '2026-03-07' } })
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Apply now' })).not.toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('To (UTC)'), { target: { value: '2026-03-08' } })
    fireEvent.change(screen.getByRole('combobox', { name: 'Sport' }), { target: { value: 'cycling' } })
    const options = { from: '2026-03-08', to: '2026-03-08', sport_type: 'cycling' }
    expect(await screen.findByText('Checked 80 of 80 activities in the selection.')).toBeInTheDocument()
    expect(screen.getByText('Cycling · 2026-03-08 – 2026-03-08 (UTC)')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Apply now' }))
    if (selected === 'all') {
      expect(dryRunAllRules).toHaveBeenLastCalledWith(0, options, expect.any(AbortSignal))
      await waitFor(() => expect(applyRules).toHaveBeenLastCalledWith(options))
    } else {
      expect(dryRunSingleRule).toHaveBeenLastCalledWith(selected, true, 0, options, expect.any(AbortSignal))
      await waitFor(() => expect(applySingleRule).toHaveBeenLastCalledWith(selected, options))
    }
  })

  it('hides both override checkboxes on gear rules', async () => {
    const gearRule = makeRule({
      id: 'gear-rule',
      trigger_event: 'on_gear_usage_update',
      actions: [{ action: 'notify', params: { template: 'Service due' } }],
    })
    vi.mocked(dryRunSingleRule).mockResolvedValueOnce({
      target: 'gear',
      matches: [],
      total_matches: 0,
      truncated: false,
      gear_matches: [],
      scanned_gear: 1,
      total_gear: 1,
      definition: gearRule,
      definition_digest: 'b'.repeat(64),
    })

    renderPreview('gear-rule', [gearRule])
    expect(await screen.findByText(/Service due/)).toBeInTheDocument()
    expect(screen.queryByLabelText('From (UTC)')).not.toBeInTheDocument()
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
  })

  it('displays localized labels for ineligible_sport, protected_modifier, and removed_by_user reasons plus system tag summaries', async () => {
    const emptyBefore = { status: 'no_match' as const, branch_index: null, effects: [], reasons: [] }
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [
        {
          activity_id: 'act-1',
          activity_title: 'Morning Run',
          rules: [
            { rule_name: 'Race tagger', action: 'add_tag: Wettkampf', suppressed: false },
            { rule_name: 'Custom lift', action: 'add_tag: Lift', suppressed: true },
          ],
        },
      ],
      total_matches: 1,
      truncated: false,
      suppressed_tag_removals_total: 1,
      suppressed_tag_removal_activities_total: 1,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 1,
        truncated: false,
        items: [
          {
            activity_id: 'act-1',
            rule_id: 'rule-1',
            kind: 'skipped',
            before: emptyBefore,
            after: {
              status: 'matched',
              branch_index: 0,
              reasons: [],
              effects: [
                {
                  type: 'action',
                  action: 'add_tag',
                  target: 'tag',
                  executable: false,
                  reason: 'ineligible_sport',
                },
                {
                  type: 'action',
                  action: 'remove_tag',
                  target: 'tag',
                  executable: false,
                  reason: 'protected_modifier',
                },
                {
                  type: 'action',
                  action: 'add_tag',
                  target: 'tag',
                  executable: false,
                  reason: 'removed_by_user',
                },
              ],
            },
          },
        ],
      },
    })

    renderPreview('all')

    expect(await screen.findByText(/Tag Not applicable for this sport type/)).toBeInTheDocument()
    expect(screen.getByText(/Remove tag Protected by activity modifier/)).toBeInTheDocument()
    expect(screen.getByText(/Tag Manually removed/)).toBeInTheDocument()
    expect(screen.getByText(/Race tagger → Tag Race/)).toBeInTheDocument()
    expect(screen.getByText(/Custom lift → Tag Lift/)).toBeInTheDocument()
  })

  it.each([
    ['gear_assigned', /Gear is already assigned/],
    ['gear_stored', /Gear was in storage at that time/],
    ['gear_retired', /Gear was retired at that time/],
    ['gear_unresolved', /Assignment unclear: decide in the workshop/],
  ] as const)('explains why the rule skips gear: %s', async (reason, text) => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [],
      total_matches: 0,
      truncated: false,
      suppressed_tag_removals_total: 0,
      suppressed_tag_removal_activities_total: 0,
      comparison: {
        added_count: 0,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 1,
        truncated: false,
        items: [
          {
            activity_id: 'act-1',
            rule_id: 'rule-1',
            kind: 'skipped',
            before: { status: 'no_match', branch_index: null, effects: [], reasons: [] },
            after: {
              status: 'matched',
              branch_index: 0,
              reasons: [],
              effects: [{ type: 'action', action: 'set_gear', target: 'gear', executable: false, reason }],
            },
          },
        ],
      },
    })

    renderPreview('all')

    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it('localizes system tags inside single-rule preview RuleSummary via fetched tags', async () => {
    vi.mocked(dryRunSingleRule).mockResolvedValueOnce({
      matches: [{ activity_id: 'act-1', activity_title: 'Morning Run' }],
      total_matches: 1,
      truncated: false,
      suppressed_tag_removals_total: 0,
      suppressed_tag_removal_activities_total: 0,
      comparison: {
        added_count: 1,
        removed_count: 0,
        changed_count: 0,
        skipped_count: 0,
        truncated: false,
        items: [],
      },
    })

    renderPreview('rule-1')

    expect(await screen.findByText(/Tag\("Race"\)/)).toBeInTheDocument()
  })
})
