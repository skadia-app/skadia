import { fireEvent, render, screen, within } from '@testing-library/react'
import { useEffect } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { EditorDialog } from './Maintenance'
import { cancelCare, eventLegacy } from './commands'
import type { CareEditor, CareRow, MaintenanceProps } from './types'
import type {
  MeasurementStatus,
  ServiceEvent,
  ServicePoint,
  ServiceSeries,
  ServiceTask,
  TaskStatus,
  WorkshopView,
} from '@/api/workshop'

const { owner, recorded } = vi.hoisted(() => ({
  owner: vi.fn(() => 'owner'),
  /** What the editors read for the equipment or part they work on. */
  recorded: { view: {} as Partial<WorkshopView>, state: {} },
}))

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('../useRecords', async () => {
  const { records } = await import('@/test/workshopDetailFixtures')
  return { useRecords: () => records(recorded.view, recorded.state) }
})
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: owner,
}))

const target = { kind: 'part', id: 'chain' }
const start = '2025-01-21T07:15:29.123456Z'
const task: ServiceTask = {
  id: 'first-task',
  operationId: 'original-task-op',
  name: 'Kette reinigen',
  target,
  zone: 'Europe/Berlin',
  start,
  conditions: [{ metric: 'distance_m', limit: 500000 }],
}
const care: CareRow['care'] = {
  definitions: [task, { ...task, id: 'second-task', name: 'Kette prüfen' }],
  tasks: null,
  forecasts: null,
  series: null,
  measurements: null,
}
const row: CareRow = { name: 'Alltagskette', target, care }
const onReview = vi.fn<MaintenanceProps['onReview']>()
const props = {
  rows: [row],
  zone: 'Europe/Berlin',
  now: '2025-01-21T12:00:00Z',
  onReview,
}

const button = (name: string) => screen.getByRole('button', { name })
const dialog = () => within(screen.getByRole('dialog'))
function enter(label: string, value: string) {
  fireEvent.change(dialog().getByLabelText(label, { exact: true }), { target: { value } })
}

beforeEach(() => {
  onReview.mockClear()
  recorded.view = { operations: [], evidence: [], events: [], points: [] }
  recorded.state = {}
  owner.mockReturnValue('owner')
})

describe('Workshop maintenance review batches', () => {
  it('starts a new maintenance entry at a preset past instant and submits that time', () => {
    const at = '2025-01-10T08:00:00Z'
    render(<EditorDialog editor={{ kind: 'event', target, presetTime: { at } }} props={props} onClose={vi.fn()} />)
    expect(dialog().getByLabelText('Zeitpunkt')).toHaveValue('original')
    enter('Durchgeführte Arbeit', 'Kette gewachst')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { kind: 'service', target, at, data: { service: { event: { description: 'Kette gewachst' } } } },
    ])
  })

  it('starts a new maintenance entry now when no instant is preset', () => {
    render(<EditorDialog editor={{ kind: 'event', target }} props={props} onClose={vi.fn()} />)
    expect(dialog().getByLabelText('Zeitpunkt')).toHaveValue('now')
  })

  it('takes new work while the recorded entries load, but lets a correction wait for them', () => {
    const retry = vi.fn()
    recorded.view = {}
    recorded.state = { failed: true, retry }
    const event: ServiceEvent = { id: 'event', operationId: 'event', order: 1, target, at: start, notes: 'Heißwachs' }
    const { unmount } = render(<EditorDialog editor={{ kind: 'event', target }} props={props} onClose={vi.fn()} />)
    enter('Durchgeführte Arbeit', 'Kette gewachst')
    expect(button('Änderungen prüfen')).toBeEnabled()
    unmount()
    render(<EditorDialog editor={{ kind: 'event', target, event }} props={props} onClose={vi.fn()} />)
    expect(dialog().queryByLabelText('Notizen')).toBeNull()
    fireEvent.click(button('Erneut versuchen'))
    expect(retry).toHaveBeenCalled()
    expect(button('Abbrechen')).toBeInTheDocument()
  })

  it('records an entry with costs at the moment it is sent, not when its form was opened', async () => {
    render(
      <EditorDialog
        editor={{ kind: 'event', target }}
        props={{ ...props, renderCostFields: () => null }}
        onClose={vi.fn()}
      />,
    )
    enter('Durchgeführte Arbeit', 'Kette gewachst')
    await new Promise(resolve => setTimeout(resolve, 20))
    const sent = Date.now()
    fireEvent.click(button('Änderungen prüfen'))
    expect(Date.parse(onReview.mock.calls[0][0][0].at)).toBeGreaterThanOrEqual(sent)
  })

  it('shows a stored reading in the notation of the language and takes one below zero', () => {
    const swing: ServiceSeries = { ...series, target, name: 'Spiel', unit: 'mm', limit: -0.5 }
    const point: ServicePoint = { ...reading('point', start, 1, 12.5), target }
    const rows = [{ ...row, care: { ...care, series: [swing], measurements: null } }]
    const { unmount } = render(
      <EditorDialog editor={{ kind: 'point', target, point }} props={{ ...props, rows }} onClose={vi.fn()} />,
    )
    expect(dialog().getByLabelText('Messwert in mm')).toHaveValue('12,5')
    enter('Messwert in mm', '-0,25')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.lastCall?.[0]).toMatchObject([{ data: { service: { point: { value: -0.25 } } } }])
    unmount()
    render(
      <EditorDialog editor={{ kind: 'series', target, series: swing }} props={{ ...props, rows }} onClose={vi.fn()} />,
    )
    expect(dialog().getByLabelText('Verschleißgrenze (optional)')).toHaveValue('-0,5')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.lastCall?.[0]).toMatchObject([{ data: { service: { series: { limit: -0.5 } } } }])
  })

  it('keeps the cost of an entry while its time is being typed', () => {
    const at = '2025-01-10T08:00:00Z'
    const mounted = vi.fn()
    function Cost({ at }: { at: string }) {
      useEffect(() => {
        mounted()
      }, [])
      return <input aria-label="Betrag" defaultValue="" data-at={at} />
    }
    render(
      <EditorDialog
        editor={{ kind: 'event', target, presetTime: { at } }}
        props={{ ...props, renderCostFields: context => <Cost at={context.at} /> }}
        onClose={vi.fn()}
      />,
    )
    enter('Durchgeführte Arbeit', 'Kette gewachst')
    enter('Betrag', '30')
    enter('Zeitpunkt', 'date')
    enter('Datum', '2025-01-10')
    enter('Uhrzeit', '')
    expect(dialog().getByText('Wähle einen gültigen Zeitpunkt.')).toBeInTheDocument()
    expect(dialog().getByLabelText('Betrag')).toHaveAttribute('data-at', '')
    enter('Uhrzeit', '10:00')
    expect(dialog().getByLabelText('Betrag')).toHaveValue('30')
    expect(mounted).toHaveBeenCalledOnce()
    expect(button('Änderungen prüfen')).toBeEnabled()
  })

  it('says what is missing beside the button that cannot be used yet', () => {
    const open = (editor: CareEditor, rows = [careRow()]) =>
      render(<EditorDialog editor={editor} props={{ ...props, rows }} onClose={vi.fn()} />)
    const says = (text: string) => {
      expect(button('Änderungen prüfen')).toBeDisabled()
      expect(button('Änderungen prüfen')).toHaveAccessibleDescription(text)
    }
    const task = open({ kind: 'task', target: gear })
    says('Gib einen Namen ein.')
    enter('Name der Aufgabe', 'Wachsen')
    says('Gib für jede Kennzahl einen Grenzwert über null an.')
    enter('Grenzwert (km)', '100')
    enter('Erinnerung vorher (km)', '100')
    says('Die Erinnerung muss vor dem Grenzwert liegen.')
    enter('Aufgabentyp', 'fixedDate')
    says('Gib ein Fälligkeitsdatum an.')
    task.unmount()

    const work = open({ kind: 'event', target: gear })
    says('Wähle eine erledigte Aufgabe oder beschreibe die Arbeit.')
    enter('Durchgeführte Arbeit', 'Geputzt')
    expect(button('Änderungen prüfen')).toBeEnabled()
    work.unmount()

    open({ kind: 'point', target: gear, seriesId: series.id })
    says('Gib den Messwert als Zahl an.')
    enter('Messreihe', '')
    says('Wähle eine Messreihe.')
    enter('Messreihe', ':new')
    says('Gib an, was gemessen wird.')
    enter('Messgröße', 'Längung')
    says('Gib eine Einheit an.')
  })

  it('preserves imported source identity on deletion after a correction', () => {
    const event: ServiceEvent = {
      id: 'imported-event',
      legacy: true,
      operationId: 'correction',
      order: 4,
      target,
      at: start,
    }
    expect(cancelCare(target, start, event.operationId, eventLegacy(event))).toMatchObject({
      kind: 'service',
      supersedes: 'correction',
      data: { service: { legacy: { kind: 'gear_service_events', id: 'imported-event' } } },
    })
  })

  it('keeps the stated distance when work is corrected', () => {
    const event: ServiceEvent = {
      id: 'event',
      operationId: 'event',
      order: 1,
      target,
      at: start,
      description: 'Gewachst',
      distanceM: 1200,
    }
    render(<EditorDialog editor={{ kind: 'event', target, event }} props={props} onClose={vi.fn()} />)
    enter('Durchgeführte Arbeit', 'Geölt')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { supersedes: 'event', data: { service: { event: { description: 'Geölt', distanceM: 1200 } } } },
    ])
  })
})

const since = '2025-01-01T00:00:00Z'
const gear = { kind: 'gear', id: 'bike' }
const series: ServiceSeries = {
  id: 'chain-reading',
  operationId: 'series-op',
  key: 'chain_elongation',
  name: 'Längung',
  unit: '%',
  direction: 'increasing',
  limit: 0.5,
  target: gear,
}
const taskAt = (id: string, name: string): ServiceTask => ({ ...task, id, name, target: gear, operationId: `${id}-op` })
const status = (id: string, state: TaskStatus['state']): TaskStatus => ({
  id,
  target: gear,
  oneOff: false,
  since,
  state,
  primary: 0,
})
const reading = (id: string, at: string, order: number, value: number): ServicePoint => ({
  id,
  operationId: `${id}-op`,
  seriesId: series.id,
  target: gear,
  at,
  order,
  value,
})
const measurement = (latest: ServicePoint | undefined, warning: boolean): MeasurementStatus => ({
  ...series,
  latest,
  warning,
})
const careRow = (overrides: Partial<NonNullable<CareRow['care']>> = {}): CareRow => ({
  name: 'Alltagsrad',
  target: gear,
  care: {
    definitions: [taskAt('overdue-task', 'Kette prüfen'), taskAt('current-task', 'Bremsen prüfen')],
    tasks: [status('overdue-task', 'due'), status('current-task', 'current')],
    forecasts: null,
    series: [series],
    measurements: [measurement(undefined, false)],
    ...overrides,
  },
})
describe('Workshop care view measurement presets and hosted editors', () => {
  it('says why nothing can be entered when the chosen part is missing', () => {
    render(<EditorDialog editor={{ kind: 'event', target }} props={{ ...props, rows: [] }} onClose={vi.fn()} />)
    expect(dialog().getByRole('alert')).toHaveTextContent('Dieses Teil ist hier nicht verfügbar.')
    expect(dialog().queryByRole('combobox')).toBeNull()
    expect(dialog().getByRole('button', { name: 'Abbrechen' })).toBeInTheDocument()
  })
})
