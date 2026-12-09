import '@testing-library/jest-dom/vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { TaskDefinition, TaskSchedule } from '@/api/tasks'
import TaskScheduleEditor from './TaskScheduleEditor'

const mocks = vi.hoisted(() => ({
  previewTaskSchedule: vi.fn(),
  updateTaskSchedule: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  previewTaskSchedule: mocks.previewTaskSchedule,
  updateTaskSchedule: mocks.updateTaskSchedule,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const task: TaskDefinition = {
  key: 'geodata.osm_update',
  job_type: 'geodata.osm_update',
  scope: 'system',
  locality: 'cluster',
  resource: 'geodata',
  requests: ['geodata.osm_update'],
  hidden: false,
  user_schedulable: false,
  min_interval_s: 0,
  enabled: true,
  param_fields: [],
  schedule_kinds: ['once', 'interval', 'calendar'],
}

function sched(overrides: Partial<TaskSchedule> = {}): TaskSchedule {
  return {
    id: 'osm',
    task_key: 'geodata.osm_update',
    builtin: true,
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

function renderEditor(schedule: TaskSchedule, def: TaskDefinition = task, windowEnabled = false) {
  const onSaved = vi.fn()
  const onClose = vi.fn()
  render(
    <TaskScheduleEditor
      schedule={schedule}
      task={def}
      defaultZone="UTC"
      maintenanceWindow={{ enabled: windowEnabled, start: '00:00', end: '06:00' }}
      windowZone="UTC"
      windowApplies
      onClose={onClose}
      onSaved={onSaved}
    />,
  )
  return { onSaved, onClose }
}

describe('TaskScheduleEditor', () => {
  beforeEach(() => {
    mocks.previewTaskSchedule.mockReset()
    mocks.previewTaskSchedule.mockResolvedValue({
      next_runs: ['2026-12-14T03:00:00Z', '2026-12-21T03:00:00Z', '2026-12-28T03:00:00Z'],
    })
    mocks.updateTaskSchedule.mockReset()
    mocks.updateTaskSchedule.mockImplementation(async (_id: string, patch: Partial<TaskSchedule>) => ({
      ...sched(),
      ...patch,
    }))
    mocks.addToast.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('names the dialog after its heading and the task', () => {
    renderEditor(sched())
    expect(screen.getByRole('dialog', { name: /Zeitplan bearbeiten/ })).toBeInTheDocument()
    expect(screen.getByRole('dialog', { name: /Kartendaten aktualisieren/ })).toBeInTheDocument()
  })

  it('prefills the start date with the next matching day still ahead', async () => {
    // Monday 2026-12-14 10:00 UTC: Monday 03:00 has passed, the next is a week later.
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-12-14T10:00:00Z'))
    renderEditor(sched())
    const every = screen.getByLabelText('Alle')
    await userEvent.clear(every)
    await userEvent.type(every, '2')
    const anchor = (await screen.findByLabelText('ab')) as HTMLInputElement
    expect(anchor.value).toBe('2026-12-21')
    await userEvent.clear(screen.getByLabelText('Uhrzeit'))
    await userEvent.type(screen.getByLabelText('Uhrzeit'), '23:00')
    expect(anchor.value).toBe('2026-12-14')
  })

  it('previews the next three runs for the current timing', async () => {
    renderEditor(sched())
    await waitFor(() =>
      expect(mocks.previewTaskSchedule).toHaveBeenCalledWith({
        kind: 'calendar',
        frequency: 'weekly',
        every: 1,
        weekday: 1,
        time: '03:00',
        timezone: 'UTC',
      }),
    )
    expect(await screen.findAllByRole('listitem')).toHaveLength(3)
  })

  it('saves every two weeks with a prefilled start date', async () => {
    const { onSaved } = renderEditor(sched())
    const every = screen.getByLabelText('Alle')
    await userEvent.clear(every)
    await userEvent.type(every, '2')
    const anchor = (await screen.findByLabelText('ab')) as HTMLInputElement
    expect(anchor.value).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    await userEvent.clear(anchor)
    await userEvent.type(anchor, '2026-12-15')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.updateTaskSchedule).toHaveBeenCalledWith('osm', {
        timing: {
          kind: 'calendar',
          frequency: 'weekly',
          every: 2,
          weekday: 1,
          time: '03:00',
          timezone: 'UTC',
          anchor: '2026-12-15',
        },
      }),
    )
    expect(onSaved).toHaveBeenCalled()
  })

  it('saves a monthly day', async () => {
    renderEditor(sched())
    await userEvent.selectOptions(screen.getByLabelText('Häufigkeit'), 'monthly')
    const day = screen.getByLabelText('Tag im Monat')
    await userEvent.clear(day)
    await userEvent.type(day, '15')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.updateTaskSchedule).toHaveBeenCalledWith('osm', {
        timing: { kind: 'calendar', frequency: 'monthly', every: 1, day: 15, time: '03:00', timezone: 'UTC' },
      }),
    )
  })

  it('saves a single run and blocks saving without a date', async () => {
    renderEditor(sched())
    await userEvent.selectOptions(screen.getByLabelText('Häufigkeit'), 'once')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText('Bitte ein Datum angeben.')).toBeInTheDocument()
    expect(mocks.updateTaskSchedule).not.toHaveBeenCalled()
    await userEvent.type(screen.getByLabelText('Datum'), '2026-12-24')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.updateTaskSchedule).toHaveBeenCalledWith('osm', {
        timing: { kind: 'once', run_at: '2026-12-24T03:00:00.000Z', timezone: 'UTC' },
      }),
    )
  })

  it('offers only the timing kinds the task allows', () => {
    renderEditor(sched({ timing: { kind: 'once', run_at: '2099-07-14T22:00:00Z', timezone: 'Europe/Berlin' } }), {
      ...task,
      schedule_kinds: ['once'],
    })
    const options = within(screen.getByLabelText('Häufigkeit')).getAllByRole('option')
    expect(options.map(o => (o as HTMLOptionElement).value)).toEqual(['once'])
  })

  it('offers once, interval and the calendar frequencies when the task allows all three kinds', () => {
    renderEditor(sched())
    const options = within(screen.getByLabelText('Häufigkeit')).getAllByRole('option')
    expect(options.map(o => (o as HTMLOptionElement).value)).toEqual(['once', 'interval', 'daily', 'weekly', 'monthly'])
  })

  it('names the reason when the server refuses a timing kind the task does not offer', async () => {
    mocks.updateTaskSchedule.mockRejectedValue(
      new ApiError(422, JSON.stringify({ error: 'schedule_kind_not_offered', message: 'english server text' }), {
        error: 'schedule_kind_not_offered',
        message: 'english server text',
      }),
    )
    renderEditor(sched())
    await userEvent.selectOptions(screen.getByLabelText('Häufigkeit'), 'daily')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Zeitplan konnte nicht gespeichert werden',
          message: 'Diese Aufgabe lässt sich so nicht planen. Wähle eine der angebotenen Häufigkeiten.',
        }),
      ),
    )
  })

  it('shows where a locked timing is configured instead of the editor', () => {
    renderEditor(
      sched({
        task_key: 'maintenance.readiness_reconcile',
        timing_locked: true,
        timing: { kind: 'interval', interval_seconds: 86400 },
      }),
      { ...task, key: 'maintenance.readiness_reconcile', resource: '', requests: [] },
    )
    expect(screen.getByText('Das Intervall wird über RECONCILE_TICK_INTERVAL_HOURS festgelegt.')).toBeInTheDocument()
    expect(screen.queryByLabelText('Häufigkeit')).not.toBeInTheDocument()
    expect(mocks.previewTaskSchedule).not.toHaveBeenCalled()
  })

  it('keeps a required schedule enabled', () => {
    renderEditor(sched({ required: true }))
    expect(screen.getByRole('switch', { name: 'Aktiv' })).toBeDisabled()
    expect(
      screen.getByText('Diese Aufgabe ist für den Betrieb nötig und kann nicht deaktiviert werden.'),
    ).toBeInTheDocument()
  })

  it('renders enum and bool params with catalogue labels and sends them', async () => {
    const def: TaskDefinition = {
      ...task,
      param_fields: [
        { key: 'mode', kind: 'enum', options: ['ask', 'always'], default: 'ask' },
        { key: 'tiles', kind: 'bool', default: false },
      ],
    }
    renderEditor(sched(), def)
    await userEvent.selectOptions(screen.getByLabelText('mode'), 'always')
    await userEvent.click(screen.getByRole('switch', { name: 'tiles' }))
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.updateTaskSchedule).toHaveBeenCalledWith('osm', { params: { mode: 'always', tiles: true } }),
    )
  })

  it('notes that work starts in the window when the next run lies outside', async () => {
    mocks.previewTaskSchedule.mockResolvedValue({ next_runs: ['2026-12-14T12:00:00Z'] })
    renderEditor(sched(), task, true)
    expect(await screen.findByText('Arbeit beginnt im Wartungsfenster ab 00:00 (UTC)')).toBeInTheDocument()
  })
})
