import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, fireEvent } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AutomationRulesPage from '../AutomationRulesPage'
import { ApiError } from '@/api/client'
import {
  createRule,
  fetchRules,
  applyRules,
  dryRunSingleRule,
  setGearDelivery,
  dryRunAllRules,
  updateRule,
} from '@/api/rules'
import type { AutomationRule } from '@/api/types'
import { ToastProvider, useToast } from '@/lib/toast'
import { i18n } from '@/i18n/i18n'

const userPrefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' as 'metric' | 'imperial' }))

const schedules = vi.hoisted(() => ({ list: [] as unknown[] }))

vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => userPrefs,
  useCurrentUserId: () => 'user-1',
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchUserTaskSchedules: vi.fn(async () => schedules.list),
}))

const rules: AutomationRule[] = [
  rule({ id: 'electric-sync', name: 'E-Bike', is_system: true, system_type: 'electric_sync', priority: -100 }),
  rule({ id: 'indoor-sync', name: 'Indoor', is_system: true, system_type: 'indoor_sync', priority: -100 }),
  rule({ id: 'virtual-sync', name: 'Virtuell', is_system: true, system_type: 'virtual_sync', priority: -100 }),
  rule({
    id: 'roundtrip',
    name: 'Rundtour',
    is_system: true,
    system_type: 'roundtrip',
    priority: -99,
    conditions: [{ field: 'start_end_distance_m', op: 'lte', value: 500 }],
    actions: [{ action: 'add_tag', params: { tag_id: 'tag-roundtrip' } }],
  }),
  rule({
    id: 'tuple-rule',
    name: 'MTB virtuell',
    is_system: false,
    system_type: null,
    condition_groups: [
      {
        logic: 'and',
        conditions: [
          {
            field: 'sport_tuple',
            op: 'in',
            value: [{ sport_type: 'cycling', sub_type: 'mountain', is_electric: true }],
          },
        ],
      },
    ],
    actions: [{ action: 'set_virtual', params: { virtual: true } }],
  }),
]
const baseRuleCount = rules.length

vi.mock('@/api/rules', () => ({
  fetchRules: vi.fn(async () => rules),
  createRule: vi.fn(),
  updateRule: vi.fn(),
  deleteRule: vi.fn(),
  applyRules: vi.fn(),
  dryRunAllRules: vi.fn(),
  dryRunSingleRule: vi.fn(),
  applySingleRule: vi.fn(),
  setGearDelivery: vi.fn(),
}))

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(async () => [
    { id: 'tag-roundtrip', name: 'Rundtour', is_system: true, system_code: 'round_trip' },
    { id: 'tag-race', name: 'Wettkampf', is_system: true, system_code: 'race' },
    { id: 'tag-custom-lift', name: 'Lift', is_system: false, system_code: null },
  ]),
}))

function rule(overrides: Partial<AutomationRule>): AutomationRule {
  return {
    id: 'rule',
    user_id: 'user',
    name: 'Regel',
    is_active: true,
    priority: 0,
    trigger_event: 'on_import',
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

function ToastList() {
  const { toasts } = useToast()
  return (
    <ul>
      {toasts.map(toast => (
        <li key={toast.id}>{`${toast.title} | ${toast.message ?? ''}`}</li>
      ))}
    </ul>
  )
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter>
          <AutomationRulesPage />
        </MemoryRouter>
        <ToastList />
      </ToastProvider>
    </QueryClientProvider>,
  )
  return client
}

describe('AutomationRulesPage rule summaries', () => {
  beforeEach(async () => {
    rules.splice(baseRuleCount)
    schedules.list = []
    userPrefs.locale = 'de'
    userPrefs.units = 'metric'
    await i18n.changeLanguage('de')
  })

  it('hides only readonly sync rules until the sync checkbox is enabled', async () => {
    renderPage()

    await waitFor(() => expect(screen.getByText('Rundtour')).toBeInTheDocument())
    expect(screen.getByText('System-Regeln')).toBeInTheDocument()
    expect(screen.queryByText('E-Bike')).not.toBeInTheDocument()

    fireEvent.click(screen.getByLabelText('Sync-Regeln anzeigen'))

    expect(await screen.findByText('E-Bike')).toBeInTheDocument()
    expect(screen.getByText('Indoor')).toBeInTheDocument()
    expect(screen.getByText('Virtuell')).toBeInTheDocument()
    expect(screen.queryByText(/Datenbankspalte/)).not.toBeInTheDocument()
    expect(screen.getByText(/Sportart und Sub-Sportart/)).toBeInTheDocument()
  })

  it('creates an inactive editable copy without system identity or revision metadata', async () => {
    renderPage()
    fireEvent.click(await screen.findByLabelText('Sync-Regeln anzeigen'))
    expect(screen.getAllByRole('button', { name: /duplizieren/ })).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: /Rundtour.*duplizieren/ }))
    expect(screen.getByDisplayValue('Kopie von Rundtour')).toHaveFocus()
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(createRule).toHaveBeenCalledTimes(1))
    const [copy] = vi.mocked(createRule).mock.calls[0]
    expect(copy).toEqual({
      name: 'Kopie von Rundtour',
      priority: 0,
      is_active: false,
      trigger_event: 'on_import',
      stop_on_match: false,
      apply_retroactively: false,
      branches: null,
      actions: rules[3].actions,
      conditions: rules[3].conditions,
      conditions_logic: 'and',
      condition_groups: [{ logic: 'and', conditions: rules[3].conditions }],
    })
    expect(updateRule).not.toHaveBeenCalled()
  })

  it('formats sport tuple conditions without object string leakage', async () => {
    renderPage()

    await waitFor(() => expect(screen.getByText('MTB virtuell')).toBeInTheDocument())
    expect(screen.getByText(/Sportauswahl in Radfahren \(MTB\), E-Antrieb=Ja/)).toBeInTheDocument()
    expect(screen.getByText(/Virtuell\(Ja\)/)).toBeInTheDocument()
    expect(screen.queryByText(/\[object Object\]/)).not.toBeInTheDocument()
  })

  it('localizes the page shell and primary actions', async () => {
    await i18n.changeLanguage('en')

    renderPage()

    expect(await screen.findByRole('heading', { name: 'Automation rules' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Preview' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Apply rules' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Create rule' })).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Search rules...')).toBeInTheDocument()
  })

  it('localizes rule condition and action summaries', async () => {
    await i18n.changeLanguage('en')

    renderPage()

    await waitFor(() => expect(screen.getByText('MTB virtuell')).toBeInTheDocument())
    expect(screen.getByText(/IF Sport selection in Cycling \(Mountainbike\), E-drive=Yes/)).toBeInTheDocument()
    expect(screen.getByText(/THEN Virtual\(Yes\)/)).toBeInTheDocument()
    expect(screen.queryByText(/WENN/)).not.toBeInTheDocument()
    expect(screen.queryByText(/DANN/)).not.toBeInTheDocument()
  })

  it('uses localized unknown labels for unsupported summary fields and actions', async () => {
    rules.push(
      rule({
        id: 'unknown-summary-labels',
        name: 'Unknown summary labels',
        conditions: [{ field: 'backend_private_token', op: 'eq', value: '42' }],
        actions: [
          { action: 'backend_private_action', params: {} },
          { action: 'set_field', params: { field: 'backend_private_field', value: 'x' } },
        ],
      }),
    )

    renderPage()

    await waitFor(() => expect(screen.getByText('Unknown summary labels')).toBeInTheDocument())
    expect(screen.getByText(/Unbekanntes Feld = 42/)).toBeInTheDocument()
    expect(screen.getByText(/Unbekannte Aktion\(\)/)).toBeInTheDocument()
    expect(screen.getByText(/Feld setzen\(Unbekanntes Feld = x\)/)).toBeInTheDocument()
    expect(
      screen.queryByText(/backend_private_token|backend_private_action|backend_private_field/),
    ).not.toBeInTheDocument()
  })

  it('formats numeric rule summaries with the user unit preference', async () => {
    userPrefs.locale = 'en'
    userPrefs.units = 'imperial'
    await i18n.changeLanguage('en')
    rules.push(
      rule({
        id: 'imperial-summary',
        name: 'Imperial summary',
        conditions: [
          { field: 'distance_m', op: 'gt', value: 1609.344 },
          { field: 'avg_speed_ms', op: 'gt', value: 10 },
          { field: 'avg_pace_min_km', op: 'lt', value: 5 },
          { field: 'avg_temperature_c', op: 'gt', value: 20 },
        ],
      }),
    )

    renderPage()

    await waitFor(() => expect(screen.getByText('Imperial summary')).toBeInTheDocument())
    expect(screen.getByText(/Distance > 1.0 mi/)).toBeInTheDocument()
    expect(screen.getByText(/Avg speed > 22.4 mph/)).toBeInTheDocument()
    expect(screen.getByText(/Avg pace < 8:03 min\/mi/)).toBeInTheDocument()
    expect(screen.getByText(/Avg temperature > 68 °F/)).toBeInTheDocument()
    expect(screen.queryByText(/km\/h|min\/km|°C/)).not.toBeInTheDocument()
  })

  it('hints at a capped dry-run scan', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(dryRunAllRules).mockResolvedValue({
      matches: [],
      total_matches: 0,
      truncated: false,
      scanned_activities: 500,
      total_activities: 1200,
      scan_capped: true,
    })

    renderPage()

    fireEvent.click(await screen.findByRole('button', { name: 'Preview' }))

    expect(await screen.findByText(/Only the newest 500 of 1,200 activities were checked\./)).toBeInTheDocument()
    expect(screen.getByText('No activities in the preview.')).toBeInTheDocument()
  })

  describe('rule warnings and the start-task action', () => {
    const SCHEDULE_ID = '11111111-1111-4111-8111-111111111111'

    function runTaskRule(overrides: Partial<AutomationRule>) {
      return rule({
        id: 'run-task-rule',
        name: 'Nach dem Import starten',
        actions: [{ action: 'run_task', params: { schedule_id: SCHEDULE_ID } }],
        ...overrides,
      })
    }

    function scheduleOf(overrides: Record<string, unknown> = {}) {
      return {
        id: SCHEDULE_ID,
        task_key: 'activities.recompute',
        label: 'Nur Klettern',
        timing: { kind: 'manual' },
        enabled: true,
        ...overrides,
      }
    }

    it.each([
      ['gear_reference_invalid', /Eine Ausrüstung dieser Regel wurde übersprungen/],
      ['task_not_found', /Die geplante Aufgabe dieser Regel gibt es nicht mehr oder sie gehört nicht zu deinem Konto/],
      ['task_disabled', /Die geplante Aufgabe dieser Regel ist deaktiviert/],
      ['task_not_startable', /Die Aufgabe dieser Regel lässt sich nicht starten/],
      ['invalid_reference', /Ein verknüpfter Tag oder Eintrag dieser Regel wurde gelöscht/],
    ])('shows the %s warning in the user language, not the server message', async (code, text) => {
      rules.push(
        runTaskRule({
          last_warning_at: '2026-12-09T10:30:00Z',
          last_warning_code: code,
          last_warning_message: 'Aufgabe 123 ist deaktiviert',
        }),
      )

      renderPage()

      const note = await screen.findByRole('status')
      expect(note).toHaveTextContent(text)
      expect(note).toHaveTextContent(/zuletzt .*2026/)
      expect(screen.queryByText(/Aufgabe 123 ist deaktiviert/)).not.toBeInTheDocument()
    })

    it('localizes the warning', async () => {
      await i18n.changeLanguage('en')
      rules.push(runTaskRule({ last_warning_at: '2026-12-09T10:30:00Z', last_warning_code: 'task_disabled' }))

      renderPage()

      expect(await screen.findByRole('status')).toHaveTextContent(
        'The scheduled task of this rule is disabled. Enable it in the Workshop, otherwise the rule starts nothing.',
      )
    })

    it('words a code it does not know generically and never shows its message', async () => {
      rules.push(
        runTaskRule({
          last_warning_at: '2026-12-09T10:30:00Z',
          last_warning_code: 'future_code',
          last_warning_message: 'internal detail',
        }),
      )

      renderPage()

      expect(await screen.findByRole('status')).toHaveTextContent(
        'Die Regel hat beim letzten Lauf einen Hinweis gemeldet.',
      )
      expect(screen.queryByText(/future_code|internal detail/)).not.toBeInTheDocument()
    })

    it('shows the warning without a time when the server sends none', async () => {
      rules.push(runTaskRule({ last_warning_code: 'task_disabled', last_warning_at: null }))

      renderPage()

      const note = await screen.findByRole('status')
      expect(note).toHaveTextContent(/ist deaktiviert/)
      expect(note).not.toHaveTextContent('zuletzt')
    })

    it('shows no note for a rule without a warning', async () => {
      rules.push(runTaskRule({ last_warning_code: null }))

      renderPage()

      await waitFor(() => expect(screen.getByText('Nach dem Import starten')).toBeInTheDocument())
      expect(screen.queryByRole('status')).not.toBeInTheDocument()
    })

    it('names the schedule an action starts in the rule summary', async () => {
      schedules.list = [scheduleOf()]
      rules.push(runTaskRule({}))

      renderPage()

      expect(await screen.findByText(/Aufgabe starten\("Nur Klettern"\)/)).toBeInTheDocument()
    })

    describe('saving a rule fails', () => {
      async function saveEditedRule() {
        rules.push(runTaskRule({ conditions: [{ field: 'sport_type', op: 'eq', value: 'cycling' }] }))
        renderPage()
        fireEvent.click(await screen.findByText('Nach dem Import starten'))
        fireEvent.click(await screen.findByRole('button', { name: 'Speichern' }))
      }

      it('explains a schedule the server refuses in the user language', async () => {
        vi.mocked(updateRule).mockRejectedValueOnce(
          new ApiError(400, '', {
            title: 'Bad Request',
            detail: 'invalid rule reference: task_schedule',
          }),
        )

        await saveEditedRule()

        const toast = await screen.findByText(/Regel konnte nicht gespeichert werden/)
        expect(toast).toHaveTextContent('Der gewählte Zeitplan ist nicht mehr verfügbar')
        expect(toast).not.toHaveTextContent('invalid rule reference')
        expect(screen.getByLabelText('Geplante Aufgabe')).toBeInTheDocument()
      })

      it('localizes a structured rule diagnostic without rendering the raw response', async () => {
        vi.mocked(updateRule).mockRejectedValueOnce(
          new ApiError(400, 'raw diagnostic', { code: 'invalid_reference', path: 'conditions' }),
        )
        await saveEditedRule()
        const toast = await screen.findByText(/Regel konnte nicht gespeichert werden/)
        expect(toast).toHaveTextContent('Ein verknüpfter Eintrag ist nicht verfügbar.')
        expect(toast).not.toHaveTextContent('raw diagnostic')
      })

      it('shows the server detail for any other refusal', async () => {
        vi.mocked(updateRule).mockRejectedValueOnce(
          new ApiError(400, '', { title: 'Bad Request', detail: 'invalid rule reference: tag' }),
        )

        await saveEditedRule()

        expect(await screen.findByText(/Regel konnte nicht gespeichert werden/)).toHaveTextContent(
          'invalid rule reference: tag',
        )
      })
    })

    it('names the schedule whatever the case of the stored id', async () => {
      rules.push(
        runTaskRule({ actions: [{ action: 'run_task', params: { schedule_id: SCHEDULE_ID.replace(/1/g, 'A') } }] }),
      )
      schedules.list = [scheduleOf({ id: SCHEDULE_ID.replace(/1/g, 'a') })]

      renderPage()

      expect(await screen.findByText(/Aufgabe starten\("Nur Klettern"\)/)).toBeInTheDocument()
    })

    it('says so when the schedule of an action no longer exists', async () => {
      rules.push(runTaskRule({}))

      renderPage()

      expect(await screen.findByText(/Aufgabe starten\(Zeitplan nicht gefunden\)/)).toBeInTheDocument()
      expect(screen.queryByText(new RegExp(SCHEDULE_ID))).not.toBeInTheDocument()
    })
  })
})

describe('Saved rule previews', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    rules.splice(baseRuleCount)
    await i18n.changeLanguage('en')
  })
  it('distinguishes suppressed actions in ordinary matches even when the comparison is empty', async () => {
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [
        {
          activity_id: 'a',
          activity_title: 'Training',
          rules: [
            { rule_name: 'Send reminder', action: 'notify', suppressed: true },
            { rule_name: 'Rename ride', action: 'set_name', suppressed: true, reason: 'manual_title' },
            { rule_name: 'Label outing', action: 'add_tag: Ride', suppressed: false },
          ],
        },
      ],
      total_matches: 1,
      truncated: false,
    })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Preview' }))
    expect(await screen.findByText(/Send reminder/)).toHaveTextContent('Suppressed')
    expect(screen.getByText(/Rename ride/)).toHaveTextContent('Manual title protected')
    expect(screen.getByText(/Label outing/)).not.toHaveTextContent('Suppressed')
  })

  it('localizes verified system tags in preview matches without hijacking custom tags', async () => {
    rules.push(rule({ id: 'race-rule', name: 'Race Rule' }))
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [
        {
          activity_id: 'act-1',
          activity_title: 'Sunday Ride',
          rules: [
            { rule_name: 'Race Rule', action: 'add_tag: Wettkampf', suppressed: false },
            { rule_name: 'Custom Lift Rule', action: 'add_tag: Lift', suppressed: false },
          ],
        },
      ],
      total_matches: 1,
      truncated: false,
    })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Preview' }))
    expect(await screen.findByText(/Race Rule → Tag Race/)).toBeInTheDocument()
    expect(screen.getByText(/Custom Lift Rule → Tag Lift/)).toBeInTheDocument()
  })

  it.each([409, 412])('preserves the original revision on %i until the draft is explicitly replaced', async status => {
    const original = rule({
      name: 'Initial',
      conditions: [{ field: 'sport_type', op: 'eq', value: 'cycling' }],
      actions: [{ action: 'notify', params: { template: 'Ready' } }],
    })
    rules.push(original)
    const latest = { ...original, name: 'Remote', priority: 12, version: 4 }
    const conflict = new ApiError(
      status,
      'raw conflict',
      status === 409 ? { code: 'version_conflict', rule: latest } : { ...latest },
    )
    vi.mocked(updateRule).mockRejectedValueOnce(conflict).mockRejectedValueOnce(conflict).mockResolvedValueOnce(latest)
    const client = renderPage()
    fireEvent.change(await screen.findByPlaceholderText('Search rules...'), { target: { value: 'Init' } })
    fireEvent.click(await screen.findByText('Initial'))
    fireEvent.change(screen.getByDisplayValue('Initial'), { target: { value: 'Draft' } })
    client.setQueryData(['automation-rules', 'user-1'], [latest, rule({ id: 'extra', name: 'Initial extra' })])
    await screen.findByText('Initial extra')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Keep draft' }))
    expect(updateRule).toHaveBeenLastCalledWith(original.id, { name: 'Draft', version: 3 })
    expect(screen.getByDisplayValue('Draft')).toBeInTheDocument()
    fireEvent.change(screen.getByDisplayValue('0'), { target: { value: '2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    const reload = await screen.findByRole('button', { name: 'Load latest version' })
    expect(updateRule).toHaveBeenLastCalledWith(
      original.id,
      expect.objectContaining({ priority: 2, name: 'Draft', version: 3, actions: original.actions }),
    )
    expect(screen.queryByText(/raw conflict/)).toBeNull()
    vi.mocked(fetchRules).mockResolvedValueOnce([latest])
    fireEvent.click(reload)
    fireEvent.change(await screen.findByDisplayValue('Remote'), { target: { value: 'Final' } })
    expect(screen.getByDisplayValue('12')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(updateRule).toHaveBeenLastCalledWith(original.id, { name: 'Final', version: 4 }))
  })

  it('guards a toggle with the displayed revision and refreshes on conflict', async () => {
    vi.mocked(updateRule).mockRejectedValueOnce(new ApiError(412, 'raw conflict'))
    renderPage()
    fireEvent.click(await screen.findByRole('switch', { name: /MTB virtuell/ }))
    expect(await screen.findByText(/Check its current state/)).toBeInTheDocument()
    expect(updateRule).toHaveBeenCalledWith('tuple-rule', { is_active: false, version: 3 })
    expect(fetchRules).toHaveBeenCalledTimes(2)
  })

  it('keeps malformed rules visible and renameable without writing a replacement definition', async () => {
    const saved = rule({
      name: 'Damaged rule',
      branches: [null] as unknown as AutomationRule['branches'],
      conditions: [{ field: 'title', op: 'eq', value: 'stale mirror' }],
      actions: [{ action: 'notify', params: { template: 'ignored' } }],
    })
    rules.push(saved)
    vi.mocked(updateRule).mockResolvedValueOnce(saved)
    renderPage()
    expect(await screen.findByText(/cannot be read/)).toBeInTheDocument()
    expect(screen.getByText('MTB virtuell')).toBeInTheDocument()
    expect(screen.queryByText(/stale mirror/)).toBeNull()
    fireEvent.click(screen.getByText('Damaged rule'))
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    fireEvent.change(screen.getByDisplayValue('Damaged rule'), { target: { value: 'Check later' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(updateRule).toHaveBeenCalledWith(saved.id, { name: 'Check later', version: 3 }))
  })

  it('compares before any bulk change and marks uncertain earlier results', async () => {
    const state = { status: 'matched' as const, branch_index: null, effects: [], reasons: [] }
    vi.mocked(dryRunAllRules).mockResolvedValueOnce({
      matches: [],
      total_matches: 0,
      truncated: false,
      comparison: {
        added_count: 0,
        changed_count: 0,
        removed_count: 0,
        skipped_count: 1,
        truncated: false,
        items: [
          {
            kind: 'skipped',
            activity_id: 'a',
            rule_id: 'roundtrip',
            before_uncertain: true,
            before: {
              ...state,
              status: 'no_match',
              effects: [
                {
                  type: 'retraction',
                  action: 'set_field',
                  target: 'is_round_trip',
                  executable: false,
                  reason: 'manual_assignment',
                },
              ],
            },
            after: { ...state, status: 'invalid', reasons: ['invalid_branch'] },
          },
        ],
      },
    })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Apply rules' }))
    expect(await screen.findByText(/Earlier result is uncertain/)).toBeInTheDocument()
    expect(screen.getByText(/Existing assignment protected/)).toHaveTextContent('Round trip')
    expect(screen.getByText('Check the order of the branches.')).toBeInTheDocument()
    expect(applyRules).not.toHaveBeenCalled()
    expect(screen.getByText(/manually assigned tags/)).toBeInTheDocument()
  })
  it('presents the previewed delivery targets without revealing secrets or applying the gear rule', async () => {
    const saved = rule({
      name: 'Distance alert',
      trigger_event: 'on_gear_usage_update',
      conditions: [{ field: 'gear_total_distance_m', op: 'gt', value: 10000 }],
      actions: [
        { action: 'webhook', params: { url: 'https://example.org/secret-path?token=secret' } },
        { action: 'notify', params: { template: 'Service due' } },
      ],
    })
    rules.push({ ...saved, actions: [] })
    const definition_digest = 'a'.repeat(64)
    vi.mocked(dryRunSingleRule).mockResolvedValueOnce({
      target: 'gear',
      matches: [],
      total_matches: 0,
      truncated: false,
      gear_matches: [],
      scanned_gear: 0,
      total_gear: 0,
      definition: saved,
      definition_digest,
    })
    vi.mocked(setGearDelivery).mockResolvedValueOnce({ delivery_enabled: true })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Review delivery' }))
    expect(await screen.findByText('(https://example.org)', { exact: false })).toBeInTheDocument()
    expect(screen.getByText(/Service due/)).toBeInTheDocument()
    expect(screen.queryByText(/secret/)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Apply now' })).toBeNull()
    expect(setGearDelivery).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Enable delivery' }))
    await waitFor(() => expect(setGearDelivery).toHaveBeenCalledWith(saved.id, { enabled: true, definition_digest }))
  })
})

describe('Saved rule safeguards', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    rules.splice(baseRuleCount)
    await i18n.changeLanguage('en')
  })
  it('does not expose approval for a different rule returned by a stale gear preview', async () => {
    const saved = rule({
      name: 'Inspect gear',
      trigger_event: 'on_gear_usage_update',
      actions: [{ action: 'notify', params: { template: 'Measure' } }],
    })
    rules.push(saved)
    vi.mocked(dryRunSingleRule).mockResolvedValueOnce({
      target: 'gear',
      matches: [],
      total_matches: 0,
      truncated: false,
      gear_matches: [],
      scanned_gear: 0,
      total_gear: 0,
      definition: { ...saved, id: 'different' },
      definition_digest: 'a'.repeat(64),
    })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Review delivery' }))
    await screen.findByRole('dialog')
    await waitFor(() => expect(screen.queryByText('Checking...')).toBeNull())
    expect(screen.queryByRole('button', { name: 'Enable delivery' })).toBeNull()
  })
  it('uses the comparison page even if the match page is empty and never applies an inactive rule', async () => {
    const saved = rule({ id: 'paused', name: 'Paused', is_active: false })
    rules.push(saved)
    const result = {
      matches: [],
      total_matches: 0,
      truncated: false,
      comparison: { added_count: 0, changed_count: 0, removed_count: 51, skipped_count: 0, truncated: true, items: [] },
    }
    vi.mocked(dryRunSingleRule)
      .mockResolvedValueOnce(result)
      .mockResolvedValueOnce({ ...result, comparison: { ...result.comparison, truncated: false } })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Simulate' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Next' }))
    await waitFor(() =>
      expect(dryRunSingleRule).toHaveBeenLastCalledWith('paused', true, 50, undefined, expect.any(AbortSignal)),
    )
    expect(screen.queryByRole('button', { name: 'Apply now' })).toBeNull()
  })
  it('uses OR in groups, hides stale null operands and ignores the flat mirror', async () => {
    rules.push(
      rule({
        name: 'Missing gear',
        conditions: [{ field: 'title', op: 'eq', value: 'stale mirror' }],
        condition_groups: [
          {
            logic: 'or',
            conditions: [
              { field: 'gear_id', op: 'is_null', value: 'old-gear-id' },
              { field: 'title', op: 'eq', value: 'ride' },
            ],
          },
        ],
      }),
    )
    renderPage()
    expect(await screen.findByText(/is empty OR Title = ride/)).toBeInTheDocument()
    expect(screen.queryByText(/stale mirror|old-gear-id/)).toBeNull()
  })
})
