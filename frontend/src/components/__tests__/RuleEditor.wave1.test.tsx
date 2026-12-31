import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RuleEditor from '../RuleEditor'
import { fetchDevices } from '@/api/hardware'
import { fetchTags, type Tag } from '@/api/tags'
import { parseBranches, serializeBranches } from '../rule-editor/normalize'
import type { AutomationRule, RuleCondition } from '@/api/types'
import { i18n } from '@/i18n/i18n'

vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'user-1',
}))
vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchUserTaskSchedules: vi.fn(async () => []),
}))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(async () => []) }))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/segments', () => ({
  fetchSegments: vi.fn(async () => ({ segments: [], has_more: false })),
}))
vi.mock('maplibre-gl', () => ({ default: {} }))

const ACTIONS = [{ action: 'set_sport_type', params: { sport_type: 'cycling' } }]

function renderEditor(seed: Partial<AutomationRule>, onSave = vi.fn()) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <RuleEditor
        initialData={{
          name: 'Regel',
          priority: 0,
          trigger_event: 'on_import',
          stop_on_match: false,
          condition_groups: [
            {
              logic: 'and',
              conditions: [{ field: 'sport_type', op: 'eq', value: 'cycling' }],
            },
          ],
          actions: ACTIONS,
          ...seed,
        }}
        onSave={onSave}
        onCancel={() => {}}
      />
    </QueryClientProvider>,
  )
  return onSave
}

function mainGroup(condition: RuleCondition) {
  return [{ logic: 'and' as const, conditions: [condition] }]
}

function withElseIf(branchCondition: RuleCondition) {
  return [
    {
      type: 'if' as const,
      condition_groups: mainGroup({
        field: 'sport_type',
        op: 'eq',
        value: 'cycling',
      }),
      actions: ACTIONS,
    },
    {
      type: 'else_if' as const,
      condition_groups: mainGroup(branchCondition),
      actions: ACTIONS,
    },
  ]
}

const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
const ERROR = 'Numerische Bedingung braucht einen gültigen Zahlenwert in Gruppe 1'
const BRANCH_ERROR = 'Numerische Bedingung braucht einen gültigen Zahlenwert im Zweig „Sonst wenn“ 1, Gruppe 1'

describe('RuleEditor wave 1 safety', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('rejects recursive prefixes and keeps the manual override when the text changes', async () => {
    const onSave = renderEditor({ actions: [{ action: 'prepend_title', params: { template: '{ title |Default}' } }] })
    submit()
    expect(onSave).not.toHaveBeenCalled()
    expect(await screen.findByText(/Für .*title.* brauchst du/)).toBeInTheDocument()
    fireEvent.click(screen.getByLabelText('Auch manuell bearbeitete Titel ändern'))
    fireEvent.change(screen.getByDisplayValue('{ title |Default}'), { target: { value: 'Tour' } })
    submit()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].actions).toEqual([
      { action: 'prepend_title', params: { template: 'Tour', overwrite_manual: true } },
    ])
  })

  it('sends branches: null after the last branch is removed', async () => {
    const onSave = renderEditor({
      branches: withElseIf({ field: 'distance_m', op: 'gt', value: '1000' }),
    })

    fireEvent.click(screen.getByRole('button', { name: 'Zweig entfernen' }))
    submit()

    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0]).toHaveProperty('branches', null)
  })

  it.each(['', '   '])('blocks an empty numeric condition (%j) in the main group', async value => {
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'distance_m', op: 'gt', value }),
    })

    submit()

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(ERROR))
    expect(onSave).not.toHaveBeenCalled()
  })

  it.each(['', '   '])('blocks an empty numeric condition (%j) in an else_if branch', async value => {
    const onSave = renderEditor({
      branches: withElseIf({ field: 'distance_m', op: 'gt', value }),
    })

    submit()

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(BRANCH_ERROR))
    expect(onSave).not.toHaveBeenCalled()
  })

  it('blocks an incomplete between range', async () => {
    const onSave = renderEditor({
      condition_groups: mainGroup({
        field: 'distance_m',
        op: 'between',
        value: '100,',
      }),
    })

    submit()

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(ERROR))
    expect(onSave).not.toHaveBeenCalled()
  })

  it('allows is_null on a numeric field without a value', async () => {
    const onSave = renderEditor({
      condition_groups: mainGroup({
        field: 'distance_m',
        op: 'is_null',
        value: '',
      }),
    })

    submit()

    await waitFor(() => expect(onSave).toHaveBeenCalled())
  })

  it('drops a legacy webhook allowlist when saving', async () => {
    const onSave = renderEditor({
      actions: [
        ...ACTIONS,
        {
          action: 'webhook',
          params: { url: 'https://example.com/hook', allowlist: ['example.com'] },
        },
      ],
    })

    submit()

    await waitFor(() => expect(onSave).toHaveBeenCalled())
    const saved = onSave.mock.calls[0][0] as AutomationRule
    const webhook = saved.actions.find(a => a.action === 'webhook')
    expect(webhook?.params).toEqual({ url: 'https://example.com/hook' })
  })
})

vi.mock('@/hooks/useBaseMapStyle', () => ({ useBaseMapStyle: () => ({ style: null, styleKey: null }) }))

describe('Editing saved rules', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  function save() {
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  }

  it('omits stale gear ids for null checks and preserves negative system priorities and retroactivity', () => {
    const onSave = renderEditor({
      priority: -99,
      is_system: true,
      apply_retroactively: true,
      condition_groups: mainGroup({ field: 'gear_id', op: 'is_null', value: 'old' }),
    })
    expect(screen.queryByDisplayValue(/old/)).toBeNull()
    save()
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({
        priority: -99,
        apply_retroactively: true,
        conditions: [{ field: 'gear_id', op: 'is_null' }],
      }),
    )
  })

  it('edits legacy exclusions as scoped counting actions without widening other branches', () => {
    const onSave = renderEditor({
      branches: [
        {
          type: 'if',
          condition_groups: mainGroup({ field: 'distance_m', op: 'gt', value: 1000 }),
          actions: [{ action: 'set_field', params: { field: 'exclude_from_stats', value: true } }],
        },
        {
          type: 'else',
          condition_groups: [],
          actions: [
            { action: 'set_field', params: { field: 'exclude_from_heatmap', value: false } },
            { action: 'set_counting', params: { areas: ['gear', 'load'], counts: false } },
          ],
        },
      ],
    })
    const controls = screen.getAllByRole('combobox', { name: i18n.t('automationRules.summary.actions.set_counting') })
    expect(controls.map(control => (control as HTMLSelectElement).value)).toEqual(['false', 'true', 'false'])
    const gear = screen.getAllByRole('checkbox', { name: i18n.t('counting.areas.gear.label') })
    expect(gear[0]).not.toBeChecked()
    expect(gear[2]).toBeChecked()
    fireEvent.click(gear[1])
    fireEvent.change(controls[2], { target: { value: 'true' } })
    save()
    const saved = onSave.mock.calls[0][0]
    expect(saved.actions).toEqual([
      { action: 'set_counting', params: { areas: ['totals', 'load', 'records', 'segments', 'places'], counts: false } },
    ])
    expect(saved.branches[0].actions).toEqual(saved.actions)
    expect(saved.branches[1].actions).toEqual([
      { action: 'set_counting', params: { areas: ['heatmap', 'gear'], counts: true } },
      { action: 'set_counting', params: { areas: ['gear', 'load'], counts: true } },
    ])
  })

  it.each([
    { areas: [], counts: true },
    { areas: ['load', 'load'], counts: true },
    { areas: ['gear', 'unknown'], counts: false },
    { areas: ['heatmap'], counts: 'false' },
  ])('does not save partial or ambiguous counting changes %j', params => {
    const parsed = parseBranches({
      condition_groups: mainGroup({ field: 'distance_m', op: 'gt', value: 1000 }),
      actions: [{ action: 'set_counting', params }],
    })
    expect(() => serializeBranches(parsed!, 'on_import', [], i18n.t, 'en')).toThrow(i18n.t('counting.rule.required'))
  })

  it('round-trips the saved branch actions and omits the obsolete webhook allowlist', () => {
    const branches = [
      ...withElseIf({ field: 'sport_tuple', op: 'not_in', value: [{ sport_type: 'running' }] }),
      {
        type: 'else' as const,
        condition_groups: [],
        actions: [
          { action: 'set_field', params: { field: 'hide_map', value: false } },
          { action: 'set_electric', params: { value: false } },
          { action: 'notify', params: { template: 'Ready' } },
          { action: 'webhook', params: { url: 'https://example.org/hook', allowlist: ['example.org'] } },
        ],
      },
    ]
    const onSave = renderEditor({ branches })
    fireEvent.change(screen.getByDisplayValue('Ready'), { target: { value: 'Done' } })
    save()
    const saved = onSave.mock.calls[0][0]
    expect(saved.branches[1].condition_groups[0].conditions[0].op).toBe('not_in')
    expect(saved.branches[2].actions).toEqual([
      { action: 'set_field', params: { field: 'hide_map', value: false } },
      { action: 'set_electric', params: { electric: false } },
      { action: 'notify', params: { template: 'Done' } },
      { action: 'webhook', params: { url: 'https://example.org/hook' } },
    ])
    renderEditor(saved)
    expect(screen.getAllByDisplayValue('Done')).toHaveLength(2)
  })

  it.each([{}, { value: 'false' }, { electric: true, value: false }])(
    'requires explicit repair of invalid modifier params %j',
    params => {
      const onSave = renderEditor({ actions: [{ action: 'set_electric', params }] })
      save()
      expect(onSave).not.toHaveBeenCalled()
    },
  )

  it('edits segment threshold objects and a dwell circle without losing their other keys', () => {
    const dwell = { check: 'dwell', mode: 'inside', shape: 'circle', lat: 0, lon: 0, radius_m: 200, min_dwell_s: 1800 }
    const segment_id = '10000000-0000-4000-8000-000000000001'
    const onSave = renderEditor({
      trigger_event: 'on_enrichment_complete',
      condition_groups: [
        {
          logic: 'or',
          conditions: [
            { field: 'geofence', op: 'eq', value: dwell },
            { field: 'segment_effort_rank', op: 'lte', value: { segment_id, rank: 2 } },
          ],
        },
      ],
    })
    expect(screen.getByDisplayValue('1800')).toBeInTheDocument()
    fireEvent.change(screen.getByDisplayValue('2'), { target: { value: '4' } })
    save()
    expect(onSave.mock.calls[0][0].conditions).toEqual([
      { field: 'geofence', op: 'eq', value: dwell },
      { field: 'segment_effort_rank', op: 'lte', value: { segment_id, rank: 4 } },
    ])
  })

  it('retains individual sensor choices across operators, including legacy scalar selection', () => {
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'has_sensor_type', op: 'contains', value: 'bike_power' }),
    })
    fireEvent.change(screen.getByDisplayValue('Any of'), { target: { value: 'contains_all' } })
    fireEvent.click(screen.getByRole('button', { name: 'Heart rate' }))
    save()
    expect(onSave.mock.calls[0][0].conditions).toEqual([
      { field: 'has_sensor_type', op: 'contains_all', value: ['bike_power', 'heart_rate'] },
    ])
  })

  it('tells a sensor from the app of the same name', async () => {
    vi.mocked(fetchDevices).mockImplementation(async type =>
      type === 'sensor'
        ? ([
            { id: 'pod', type, product_name: 'Synthetic pod', device_types: ['stride_speed_distance'] },
            { id: 'app', type, product_name: 'Synthetic pod', device_types: ['app_running_power'] },
          ] as Awaited<ReturnType<typeof fetchDevices>>)
        : [],
    )
    renderEditor({
      trigger_event: 'on_enrichment_complete',
      condition_groups: mainGroup({ field: 'sensor_device_ids', op: 'contains', value: [] }),
    })
    expect(await screen.findByText('Synthetic pod (app)')).toBeInTheDocument()
    expect(screen.getByText('Synthetic pod')).toBeInTheDocument()
    vi.mocked(fetchDevices).mockResolvedValue([])
  })

  it('canonicalizes only import sources and leaves saved values untouched', () => {
    const conditions = [
      { field: 'source', op: 'eq', value: 'Manual' },
      { field: 'source', op: 'not_in', value: ['Manual', 'manual'] },
      { field: 'title', op: 'eq', value: 'Manual' },
    ]
    const loaded = parseBranches({ conditions })
    expect(loaded?.[0].condition_groups[0].conditions.map(c => c.value)).toEqual(['manual', ['manual'], 'Manual'])
    expect(conditions[1].value).toEqual(['Manual', 'manual'])
  })

  it('shows legacy light phases for repair and refuses to discard them', () => {
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'time_of_day', op: 'in', value: ['nacht', 'morgen'] }),
    })
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: /morgen/ }))
    save()
    expect(onSave.mock.calls[0][0].conditions[0].value).toEqual(['nacht'])
  })

  it.each([
    { branches: [null] },
    { branches: {} },
    { branches: [{ type: 'if', condition_groups: [null] }] },
    { branches: [{ type: 'if', actions: [null] }] },
    { condition_groups: [{ logic: 'and', conditions: [null] }] },
    { condition_groups: [{ logic: 5, conditions: [] }] },
    { condition_groups: 'broken' },
    { conditions: [null] },
    { actions: {} },
    { actions: [null] },
    { actions: [{ action: 'set_field', params: [] }] },
    { conditions: [{ field: 'sport_tuple', op: 'in', value: [null] }] },
  ])('does not silently fall back to a mirror or drop malformed entries in %j', invalid => {
    const saved = { conditions: [{ field: 'title', op: 'eq', value: 'mirror' }], actions: ACTIONS, ...invalid }
    expect(parseBranches(saved as unknown as AutomationRule)).toBeNull()
  })

  it.each([
    ['has_tag', 'neq'],
    ['tags', 'contains'],
  ])('prevents import matches on weather tags in %s without losing the selection', async (field, op) => {
    const precipId = 'abcd1234-ef56-4111-abcd-1234567890ef'
    const windId = 'beef2222-cafe-4222-8222-22222222222b'
    const customId = 'dead3333-face-4333-8333-33333333333c'
    vi.mocked(fetchTags).mockResolvedValueOnce([
      { id: precipId, name: 'Drizzle', category: 'weather', is_system: true },
      { id: windId, name: 'Gale', category: 'weather', is_system: true },
      { id: customId, name: 'Storm ride', category: 'weather', is_system: false },
    ] as Tag[])
    const onSave = renderEditor({ branches: withElseIf({ field, op, value: precipId.toUpperCase() }) })
    await screen.findByRole('option', { name: 'Storm ride' })
    expect(screen.queryByRole('option', { name: 'Gale' })).toBeNull()
    expect(screen.getByRole('option', { name: 'Drizzle' })).toBeDisabled()
    expect(screen.getByText(/Weather tags/)).toBeInTheDocument()
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByDisplayValue('On import'), { target: { value: 'on_enrichment_complete' } })
    expect(screen.getByRole('option', { name: 'Gale' })).toBeEnabled()
    expect(screen.getByRole('option', { name: 'Drizzle' })).toBeEnabled()
    save()
    expect(onSave.mock.calls[0][0].branches[1].condition_groups[0].conditions[0]).toEqual({
      field,
      op,
      value: precipId,
    })
  })

  it('checks every selected tag and lets the user remove a missing target', async () => {
    const ordinary = 'dead3333-face-4333-8333-33333333333c'
    const weather = 'beef2222-cafe-4222-8222-22222222222b'
    const missing = 'dead0000-beef-4999-8999-99999999999f'
    vi.mocked(fetchTags).mockResolvedValueOnce([
      { id: ordinary, name: 'Road', category: 'custom', is_system: false },
      { id: weather, name: 'Gale', category: 'weather', is_system: true },
    ] as Tag[])
    const onSave = renderEditor({
      condition_groups: mainGroup({
        field: 'tags',
        op: 'contains_all',
        value: [ordinary, weather.toUpperCase(), missing],
      }),
    })
    await screen.findByRole('button', { name: 'Road', pressed: true })
    fireEvent.click(screen.getByRole('button', { name: new RegExp(missing) }))
    expect(screen.getByText(/Weather tags/)).toBeInTheDocument()
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Gale', pressed: true }))
    save()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].conditions[0].value).toEqual([ordinary])
  })

  it('shows a repair warning and retains unlisted missing tag IDs without crashing', async () => {
    const missingId = 'dead0000-beef-4999-8999-99999999999f'
    vi.mocked(fetchTags).mockResolvedValueOnce([
      { id: 'cafe4444-4444-4444-8444-44444444444f', name: 'Existing', category: 'custom', is_system: false },
    ] as Tag[])
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'has_tag', op: 'eq', value: missingId.toUpperCase() }),
    })
    await screen.findByRole('option', { name: 'Existing' })
    const unlistedOption = screen.getByRole('option', { name: `Unlisted (${missingId})` })
    expect(unlistedOption).toBeInTheDocument()
    const tagSelect = unlistedOption.closest('select')!
    expect(tagSelect).toHaveValue(missingId)
    expect(tagSelect).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toHaveTextContent('The selected tag is no longer available. Choose another tag.')
    save()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].conditions[0]).toEqual({
      field: 'has_tag',
      op: 'eq',
      value: missingId,
    })
  })

  it('excludes empty-ID orphan tag records from condition and action dropdowns and warns on legacy tag names', async () => {
    const validId = 'abcd1234-ef56-4789-abcd-1234567890ef'
    vi.mocked(fetchTags).mockResolvedValueOnce([
      { id: '', name: 'EmptyOrphan', category: 'custom', is_system: false },
      { id: '   ', name: 'BlankOrphan', category: 'custom', is_system: false },
      { id: validId.toUpperCase(), name: 'ValidTag', category: 'custom', is_system: false },
    ] as Tag[])
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'tags', op: 'contains', value: 'LegacyTagName' }),
      actions: [{ action: 'add_tag', params: { tag_id: validId.toUpperCase() } }],
    })
    await screen.findAllByRole('option', { name: 'ValidTag' })
    expect(screen.queryByRole('option', { name: 'EmptyOrphan' })).toBeNull()
    expect(screen.queryByRole('option', { name: 'BlankOrphan' })).toBeNull()

    const unlistedCondOption = screen.getByRole('option', { name: 'Unlisted (LegacyTagName)' })
    const condSelect = unlistedCondOption.closest('select')!
    expect(condSelect).toHaveValue('LegacyTagName')
    expect(condSelect).toHaveAttribute('aria-invalid', 'true')
    expect(
      within(condSelect)
        .getAllByRole('option')
        .map(o => (o as HTMLOptionElement).value),
    ).toEqual(['', 'LegacyTagName', validId])
    expect(screen.getByRole('alert')).toHaveTextContent('The selected tag is no longer available. Choose another tag.')

    save()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].actions).toEqual([{ action: 'add_tag', params: { tag_id: validId } }])
  })

  it('shows a repair warning on missing add_tag action references and normalizes uppercase UUIDs', async () => {
    const missingActionTagId = 'face0000-dead-4000-8000-abcdef123456'
    vi.mocked(fetchTags).mockResolvedValueOnce([
      { id: '1234abcd-ef56-4789-abcd-000000000001', name: 'Owned', category: 'custom', is_system: false },
    ] as Tag[])
    const onSave = renderEditor({
      actions: [{ action: 'remove_tag', params: { tag_id: missingActionTagId.toUpperCase() } }],
    })
    await screen.findByRole('option', { name: 'Owned' })
    const unlistedActionOption = screen.getByRole('option', { name: `Unlisted (${missingActionTagId})` })
    const actionSelect = unlistedActionOption.closest('select')!
    expect(actionSelect).toHaveValue(missingActionTagId)
    expect(actionSelect).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toHaveTextContent('The selected tag is no longer available. Choose another tag.')

    save()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].actions).toEqual([{ action: 'remove_tag', params: { tag_id: missingActionTagId } }])
  })

  it('canonicalizes uppercase hex UUIDs for catalog reference fields and actions while leaving non-UUIDs untouched', () => {
    const tagUuid = 'abcd1234-ef56-4789-abcd-1234567890ef'
    const gearUuid = 'beef0000-1111-4222-8333-abcdefabcdef'
    const segUuid = 'cafe0000-2222-4333-8444-fedcbafedcba'
    const deviceUuid = 'dead0000-3333-4444-8555-0123456789ab'
    const loaded = parseBranches({
      condition_groups: [
        {
          logic: 'and',
          conditions: [
            { field: 'has_tag', op: 'eq', value: tagUuid.toUpperCase() },
            { field: 'tags', op: 'contains', value: tagUuid.toUpperCase() },
            { field: 'gear_id', op: 'in', value: [gearUuid.toUpperCase(), gearUuid] },
            { field: 'segment_effort_rank', op: 'lte', value: { segment_id: segUuid.toUpperCase(), rank: 3 } },
            { field: 'sensor_device_ids', op: 'contains', value: [deviceUuid.toUpperCase()] },
            { field: 'title', op: 'eq', value: 'ABCD1234-EF56-4789-ABCD-1234567890EF' },
          ],
        },
      ],
      actions: [
        { action: 'add_tag', params: { tag_id: tagUuid.toUpperCase() } },
        { action: 'set_gear', params: { gear_id: gearUuid.toUpperCase() } },
      ],
    })
    expect(loaded?.[0].condition_groups[0].conditions).toEqual([
      { field: 'has_tag', op: 'eq', value: tagUuid },
      { field: 'tags', op: 'contains', value: tagUuid },
      { field: 'gear_id', op: 'in', value: [gearUuid] },
      { field: 'segment_effort_rank', op: 'lte', value: { segment_id: segUuid, rank: 3 } },
      { field: 'sensor_device_ids', op: 'contains', value: [deviceUuid] },
      { field: 'title', op: 'eq', value: 'ABCD1234-EF56-4789-ABCD-1234567890EF' },
    ])
    expect(loaded?.[0].actions).toEqual([
      { action: 'add_tag', params: { tag_id: tagUuid } },
      { action: 'set_gear', params: { gear_id: gearUuid } },
    ])

    const serialized = serializeBranches(loaded!, 'on_enrichment_complete', [], ((key: string) => key) as never, 'en')
    expect(serialized.actions).toEqual([
      { action: 'add_tag', params: { tag_id: tagUuid } },
      { action: 'set_gear', params: { gear_id: gearUuid } },
    ])
  })

  it('keeps weather substrings and highlights trigger conflicts in secondary branches', () => {
    const onSave = renderEditor({
      trigger_event: 'on_enrichment_complete',
      branches: withElseIf({ field: 'weather_condition', op: 'contains', value: 'regen' }),
    })
    fireEvent.change(screen.getByDisplayValue('After Enrichment'), { target: { value: 'on_import' } })
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByDisplayValue('On import'), { target: { value: 'on_enrichment_complete' } })
    fireEvent.change(screen.getByDisplayValue('contains'), { target: { value: 'eq' } })
    fireEvent.change(screen.getByRole('option', { name: 'Rain' }).parentElement!, { target: { value: 'Regen' } })
    save()
    expect(onSave.mock.calls[0][0].branches[1].condition_groups[0].conditions[0].value).toBe('Regen')
  })
})

describe('Rule serialization', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Save' }))

  it('blocks gear notification templates with activity placeholders', () => {
    const onSave = renderEditor({
      trigger_event: 'on_gear_usage_update',
      condition_groups: mainGroup({ field: 'gear_total_activities', op: 'gt', value: 0 }),
      actions: [{ action: 'notify', params: { template: 'Trip {city}' } }],
    })
    expect(screen.queryByRole('option', { name: 'Assign gear' })).toBeNull()
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByDisplayValue('Trip {city}'), { target: { value: 'Inspect gear' } })
    save()
    expect(onSave.mock.calls[0][0].actions).toEqual([{ action: 'notify', params: { template: 'Inspect gear' } }])
  })
  it('rejects duplicate sport actions in each branch', () => {
    const branches = withElseIf({ field: 'distance_m', op: 'eq', value: 0 })
    branches[1].actions = [...ACTIONS, ...ACTIONS]
    const onSave = renderEditor({ branches })
    save()
    expect(onSave).not.toHaveBeenCalled()
  })
  it('requires a new scalar rather than guessing which sensor or phase to retain', () => {
    const onSave = renderEditor({
      condition_groups: mainGroup({ field: 'time_of_day', op: 'in', value: ['tag', 'nacht'] }),
    })
    fireEvent.change(screen.getByDisplayValue('in'), { target: { value: 'eq' } })
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByRole('option', { name: 'Daylight' }).parentElement!, { target: { value: 'tag' } })
    save()
    expect(onSave.mock.calls[0][0].conditions[0]).toEqual({ field: 'time_of_day', op: 'eq', value: 'tag' })
  })
  it('keeps new else-if conditions ahead of the existing else and validates each branch', () => {
    const branches = [
      withElseIf({ field: 'title', op: 'eq', value: 'ride' })[0],
      { type: 'else' as const, condition_groups: [], actions: ACTIONS },
    ]
    const onSave = renderEditor({ branches })
    fireEvent.click(screen.getByRole('button', { name: '+ Else-if branch' }))
    save()
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByPlaceholderText('Value'), { target: { value: 'ride' } })
    fireEvent.click(screen.getAllByRole('button', { name: '+ Action' })[1])
    fireEvent.change(screen.getByDisplayValue('Add tag'), { target: { value: 'notify' } })
    fireEvent.change(screen.getByLabelText('Notification text'), { target: { value: 'Ride' } })
    save()
    expect(onSave.mock.calls[0][0].branches.map((b: { type: string }) => b.type)).toEqual(['if', 'else_if', 'else'])
  })
  it('does not drop a tag based on a fragment of its id in either order', () => {
    const actions = [
      { action: 'add_tag', params: { tag_id: 'indoor-name-only' } },
      { action: 'set_indoor', params: { indoor: true } },
    ]
    const onSave = renderEditor({
      actions,
      branches: [
        { type: 'if', condition_groups: mainGroup({ field: 'title', op: 'eq', value: 'test' }), actions },
        { type: 'else', condition_groups: [], actions: [...actions].reverse() },
      ],
    })
    save()
    expect(onSave.mock.calls[0][0].branches[0].actions).toEqual(actions)
    expect(onSave.mock.calls[0][0].branches[1].actions).toEqual([...actions].reverse())
  })
})
