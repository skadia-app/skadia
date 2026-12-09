import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RuleEditor from '../RuleEditor'
import type { UserTaskSchedule } from '@/api/tasks'
import type { AutomationRule } from '@/api/types'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({ fetchUserTaskSchedules: vi.fn() }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'user-1',
}))
vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchUserTaskSchedules: mocks.fetchUserTaskSchedules,
}))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(async () => []) }))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/segments', () => ({
  fetchSegments: vi.fn(async () => ({ segments: [], has_more: false })),
}))
vi.mock('maplibre-gl', () => ({ default: {} }))

const ID_WEEKLY = '11111111-1111-4111-8111-111111111111'
const ID_MANUAL_OFF = '22222222-2222-4222-8222-222222222222'
const ID_EVENT = '33333333-3333-4333-8333-333333333333'
const ID_DIRECT = '44444444-4444-4444-8444-444444444444'
const ID_GONE = '55555555-5555-4555-8555-555555555555'

function userSchedule(overrides: Partial<UserTaskSchedule>): UserTaskSchedule {
  return {
    id: 'schedule',
    task_key: 'activities.recompute',
    builtin: false,
    timing_locked: false,
    required: false,
    retired: false,
    label: null,
    params: {},
    timing: { kind: 'calendar', frequency: 'weekly', every: 1, weekday: 1, time: '03:00', timezone: 'UTC' },
    enabled: true,
    next_run_at: null,
    last_run_at: null,
    last_status: null,
    last_error: null,
    last_job_id: null,
    consecutive_failures: 0,
    running_job_id: null,
    rerun_requested: false,
    ...overrides,
  }
}

const SCHEDULES: UserTaskSchedule[] = [
  userSchedule({ id: ID_WEEKLY }),
  userSchedule({ id: ID_MANUAL_OFF, label: 'Nur Klettern', timing: { kind: 'manual' }, enabled: false }),
  userSchedule({ id: ID_EVENT, timing: { kind: 'event', event_key: 'geodata.changed' } }),
  userSchedule({ id: ID_DIRECT, interactive: true }),
]

function renderEditor(seed: Partial<AutomationRule>, onSave = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <RuleEditor
        initialData={{
          name: 'Regel',
          priority: 0,
          trigger_event: 'on_import',
          stop_on_match: false,
          condition_groups: [{ logic: 'and', conditions: [{ field: 'sport_type', op: 'eq', value: 'cycling' }] }],
          actions: [{ action: 'run_task', params: {} }],
          ...seed,
        }}
        onSave={onSave}
        onCancel={() => {}}
      />
    </QueryClientProvider>,
  )
  return onSave
}

const scheduleSelect = () => screen.getByLabelText('Geplante Aufgabe') as HTMLSelectElement
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
const optionTexts = (select: HTMLElement) =>
  within(select)
    .getAllByRole('option')
    .map(o => o.textContent)

describe('RuleEditor action "Aufgabe starten"', () => {
  beforeEach(async () => {
    mocks.fetchUserTaskSchedules.mockReset()
    mocks.fetchUserTaskSchedules.mockResolvedValue(SCHEDULES)
    await i18n.changeLanguage('de')
  })

  it('offers the action in the action list', () => {
    renderEditor({ actions: [{ action: 'add_tag', params: {} }] })
    const actionSelect = screen.getByDisplayValue('Tag hinzufügen')
    expect(within(actionSelect).getByRole('option', { name: 'Aufgabe starten' })).toBeInTheDocument()
  })

  it('offers only own schedules that are neither direct starts nor event schedules, named with their timing', async () => {
    renderEditor({})

    await waitFor(() => expect(optionTexts(scheduleSelect())).toHaveLength(3))
    expect(optionTexts(scheduleSelect())).toEqual([
      'Geplante Aufgabe wählen...',
      'Aktivitäten neu verarbeiten · wöchentlich Mo 03:00 UTC',
      'Nur Klettern · nur durch Regeln oder von Hand (deaktiviert)',
    ])
    expect(within(scheduleSelect()).queryByRole('option', { name: /bei Ereignis|nach Kartenupdates/ })).toBeNull()
  })

  it('says that the action fires only on import and after Enrichment', async () => {
    renderEditor({})
    expect(
      await screen.findByText(/Startet die Aufgabe beim Import und nach Enrichment, nicht bei „Regeln anwenden“/),
    ).toBeInTheDocument()
    expect(screen.getByText(/nicht beim Neu verarbeiten/)).toBeInTheDocument()
    expect(
      screen.getByText(
        /höchstens einmal pro Stunde; die Aufgabe selbst läuft erst nach ihrem Mindestabstand wieder\. Steht schon ein Lauf derselben Aufgabe an/,
      ),
    ).toBeInTheDocument()
  })

  it('warns when the rule trigger is one the action never fires on', async () => {
    renderEditor({ trigger_event: 'on_manual_apply' })
    expect(
      await screen.findByText(/Diese Regel läuft bei „Nur manuell“\. Dabei startet die Aktion nie eine Aufgabe/),
    ).toBeInTheDocument()
    expect(screen.queryByText(/Startet die Aufgabe beim Import/)).not.toBeInTheDocument()
  })

  it('blocks saving without a schedule and saves the chosen one', async () => {
    const onSave = renderEditor({})
    await waitFor(() => expect(optionTexts(scheduleSelect())).toHaveLength(3))

    submit()
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Geplante Aufgabe wählen'))
    expect(onSave).not.toHaveBeenCalled()

    fireEvent.change(scheduleSelect(), { target: { value: ID_WEEKLY } })
    submit()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].actions).toEqual([{ action: 'run_task', params: { schedule_id: ID_WEEKLY } }])
  })

  it('notes a disabled schedule without refusing it', async () => {
    const onSave = renderEditor({ actions: [{ action: 'run_task', params: { schedule_id: ID_MANUAL_OFF } }] })

    expect(await screen.findByText(/„Nur Klettern“ ist deaktiviert/)).toBeInTheDocument()
    submit()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
  })

  it('marks a schedule that no longer exists, keeps it selected and keeps saving what it has', async () => {
    const onSave = renderEditor({ actions: [{ action: 'run_task', params: { schedule_id: ID_GONE } }] })

    expect(await screen.findByText(/Diese geplante Aufgabe gibt es nicht mehr/)).toBeInTheDocument()
    expect(scheduleSelect().value).toBe(ID_GONE)
    expect(within(scheduleSelect()).getByRole('option', { name: 'Nicht mehr vorhanden' })).toBeInTheDocument()
    expect(scheduleSelect()).toHaveAttribute('aria-invalid', 'true')

    // Not dropped silently: the reference stays until the user picks another schedule.
    submit()
    await waitFor(() => expect(onSave).toHaveBeenCalled())
    expect(onSave.mock.calls[0][0].actions).toEqual([{ action: 'run_task', params: { schedule_id: ID_GONE } }])
  })

  it('does not call a schedule missing while the list is not loaded', async () => {
    mocks.fetchUserTaskSchedules.mockReturnValue(new Promise(() => {}))
    renderEditor({ actions: [{ action: 'run_task', params: { schedule_id: ID_GONE } }] })

    await waitFor(() => expect(mocks.fetchUserTaskSchedules).toHaveBeenCalled())
    expect(screen.queryByText(/Diese geplante Aufgabe gibt es nicht mehr/)).not.toBeInTheDocument()
    expect(scheduleSelect()).not.toHaveAttribute('aria-invalid')
  })

  it('leads to the reprocess page when no schedule can be started by a rule', async () => {
    mocks.fetchUserTaskSchedules.mockResolvedValue([SCHEDULES[2], SCHEDULES[3]])
    renderEditor({})
    expect(
      await screen.findByText(
        /Du hast noch keine geplante Aufgabe, die eine Regel starten kann\. Wähle unter „Neu verarbeiten“ die Option „Regelmäßig planen“/,
      ),
    ).toBeInTheDocument()
  })

  it('works inside an else-if branch, too', async () => {
    renderEditor({
      actions: [{ action: 'add_tag', params: {} }],
      branches: [
        {
          type: 'if',
          condition_groups: [{ logic: 'and', conditions: [{ field: 'sport_type', op: 'eq', value: 'cycling' }] }],
          actions: [{ action: 'add_tag', params: {} }],
        },
        {
          type: 'else',
          condition_groups: [],
          actions: [{ action: 'run_task', params: { schedule_id: ID_WEEKLY } }],
        },
      ],
    })
    await waitFor(() => expect(screen.getByLabelText('Geplante Aufgabe')).toBeInTheDocument())
    await waitFor(() => expect(scheduleSelect().value).toBe(ID_WEEKLY))
  })
})
