import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RuleEditor from '../RuleEditor'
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
