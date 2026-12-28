import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { countNotices } from '@/test/noticeCounts'
import { resetAuthSession } from '@/lib/authSession'
import { EditorDialog, WorkshopMaintenance } from './Maintenance'
import { cancelCare, eventLegacy } from './commands'
import type { CareEditor, CareRotationContext, CareRow, MaintenanceProps } from './types'
import type {
  MeasurementStatus,
  Notice,
  NoticePage,
  ServiceEvent,
  ServicePoint,
  ServiceSeries,
  ServiceTask,
  TaskForecast,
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

const enteredStart = '2025-01-10T09:30:00.000Z'
function enterStart() {
  enter('Zeitpunkt', 'date')
  enter('Datum', '2025-01-10')
  enter('Uhrzeit', '10:30')
}

beforeEach(() => {
  onReview.mockClear()
  recorded.view = { operations: [], evidence: [], events: [], points: [] }
  recorded.state = {}
  owner.mockReturnValue('owner')
})

describe('Workshop maintenance review batches', () => {
  it('uses the confirmed start for a fixed-date task and keeps the editor draft until commit', () => {
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung planen'))
    enter('Name der Aufgabe', 'Wachsen')
    enterStart()
    enter('Aufgabentyp', 'fixedDate')
    enter('Fälligkeitsdatum', '2027-01-05')
    enter('Erinnerung vorher (Tage)', '2')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview).toHaveBeenCalledOnce()
    const [batch, committed] = onReview.mock.calls[0]
    expect(batch).toEqual([
      expect.objectContaining({
        kind: 'service',
        target,
        ref: 'serviceTask',
        data: expect.objectContaining({
          service: expect.objectContaining({
            task: {
              name: 'Wachsen',
              start: enteredStart,
              zone: 'Europe/Berlin',
              oneOff: true,
              date: '2027-01-05',
              leadDays: 2,
            },
          }),
        }),
      }),
    ])
    expect(dialog().getByLabelText('Name der Aufgabe')).toHaveValue('Wachsen')
    act(committed)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('marks only a start somebody chose, so that calendar days can begin at the first mounting', () => {
    const calendar = { ...task, conditions: [{ metric: 'elapsed_days' as const, limit: 90 }] }
    const hint = /^Kalendertage zählen ab der ersten Montage/
    const sent = () => {
      fireEvent.click(button('Änderungen prüfen'))
      const [changes] = onReview.mock.lastCall!
      const data = changes[0].data as unknown as { service: { task: ServiceTask } }
      return data.service.task.startStated
    }
    const { unmount } = render(
      <WorkshopMaintenance {...props} rows={[{ ...row, care: { ...care, definitions: [] } as CareRow['care'] }]} />,
    )
    fireEvent.click(button('Wartung planen'))
    enter('Name der Aufgabe', 'Wachsen')
    expect(dialog().queryByText(hint)).toBeNull()
    enter('Kennzahl', 'elapsed_days')
    enter('Grenzwert (Tage)', '90')
    expect(dialog().getByText(hint)).toBeInTheDocument()
    expect(sent()).toBeUndefined()
    enterStart()
    expect(dialog().queryByText(hint)).toBeNull()
    expect(sent()).toBe(true)
    unmount()
    for (const startStated of [undefined, true]) {
      const stored = { ...care, definitions: [{ ...calendar, startStated }] } as CareRow['care']
      const view = render(<WorkshopMaintenance {...props} rows={[{ ...row, care: stored }]} />)
      fireEvent.click(button('Bearbeiten'))
      expect(sent()).toBe(startStated)
      view.unmount()
    }
  })

  it('offers what the catalog measures on the type of a part', () => {
    render(<WorkshopMaintenance {...props} rows={[{ ...row, typeKey: 'bike.chain' }]} tab="measurements" />)
    fireEvent.click(button('Neue Messreihe'))
    enter('Messvorlage', 'chain_elongation')
    enter('Verschleißgrenze (optional)', '0.5')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      {
        kind: 'service',
        target,
        data: {
          service: {
            series: { key: 'chain_elongation', name: 'Längung', unit: '%', direction: 'increasing', limit: 0.5 },
          },
        },
      },
    ])
  })

  it('validates whole tolerances and submits terms in canonical units', () => {
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung planen'))
    enter('Name der Aufgabe', 'Kette wechseln')
    enter('Kennzahl', 'activity_count')
    enter('Grenzwert (Einsätze)', '6')
    enter('Erinnerung vorher (Einsätze)', '6')
    expect(button('Änderungen prüfen')).toBeDisabled()
    enter('Erinnerung vorher (Einsätze)', '1')
    fireEvent.click(button('Bedingung hinzufügen'))
    enter('Grenzwert (km)', '12.5')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      {
        data: {
          service: {
            task: {
              conditions: [
                { metric: 'activity_count', limit: 6, lead: 1 },
                { metric: 'distance_m', limit: 12500 },
              ],
            },
          },
        },
      },
    ])
  })

  it('binds a manually confirmed usage share to the selected task start and original opening date', () => {
    const openingAt = '2025-02-01T00:00:00Z'
    const evidence = { value: 0, minimum: 0, missing: 0, conflicts: 0, provisional: false }
    const lifetime = {
      distance_m: {
        value: 560000,
        minimum: 560000,
        opening: { at: openingAt, value: 500000, source: 'manual', target, estimated: false },
        unattributed: 0,
        source: 'opening' as const,
        complete: true,
        certainty: 'exact' as const,
        historyGap: false,
        missingReadings: 0,
        estimated: false,
        conflict: false,
        provisional: false,
        before: evidence,
        after: evidence,
      },
    }
    render(<WorkshopMaintenance {...props} rows={[{ ...row, lifetime }]} />)
    fireEvent.click(button('Wartung planen'))
    enter('Name der Aufgabe', 'Intervall mit Anfangsstand')
    enterStart()
    enter('Grenzwert (km)', '100')
    fireEvent.click(dialog().getByText('Anteil am Anfangsstand bestätigen'))
    enter('Distanz in km', '35')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { data: { service: { task: { start: enteredStart } } } },
      { kind: 'share', at: openingAt, target, data: { since: enteredStart, balances: { distance_m: 35000 } } },
    ])
  })

  it('states the reminder in hours and days and keeps the stored rule until it is changed', () => {
    const service: ServiceTask = {
      ...task,
      warningPercent: 80,
      conditions: [
        { metric: 'moving_time_s', limit: 180000 },
        { metric: 'elapsed_days', limit: 365 },
      ],
    }
    render(<WorkshopMaintenance {...props} rows={[{ ...row, care: { ...care, definitions: [service] } }]} />)
    expect(screen.getByText(/^Nach 50 Std\. in Bewegung oder 365 Tagen, je nachdem, was zuerst eintritt$/)).toBeTruthy()
    fireEvent.click(button('Bearbeiten'))
    const saved = () => {
      fireEvent.click(button('Änderungen prüfen'))
      const change = onReview.mock.lastCall?.[0][0]
      return (change?.data as { service?: { task: ServiceTask } } | undefined)?.service?.task
    }
    expect(dialog().getByLabelText('Erinnerung vorher (h)')).toHaveValue('10')
    expect(dialog().getByLabelText('Erinnerung vorher (Tage)')).toHaveValue('73')
    expect(saved()).toMatchObject({ warningPercent: 80, conditions: service.conditions })
    enter('Erinnerung vorher (h)', '5')
    expect(dialog().getByText(/Erinnerung 5 Std\. oder 73 Tage vorher/)).toBeTruthy()
    expect(saved()).toMatchObject({
      warningPercent: 80,
      conditions: [
        { metric: 'moving_time_s', limit: 180000, lead: 18000 },
        { metric: 'elapsed_days', limit: 365 },
      ],
    })
    // Without a reminder for the hours the days state their own.
    enter('Erinnerung vorher (h)', '')
    expect(saved()).toMatchObject({
      warningPercent: 0,
      conditions: [
        { metric: 'moving_time_s', limit: 180000 },
        { metric: 'elapsed_days', limit: 365, lead: 73 },
      ],
    })
    fireEvent.click(dialog().getByLabelText('Erinnern, bevor der Grenzwert erreicht ist'))
    expect(saved()).toMatchObject({ warningPercent: 0, conditions: service.conditions })
  })

  it('records only the selected tasks and leaves free work without resets', () => {
    const { unmount } = render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung erfassen'))
    fireEvent.click(dialog().getByRole('checkbox', { name: 'Kette prüfen' }))
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      {
        ref: 'serviceEvent',
        data: { service: { event: { taskIds: ['second-task'] } } },
      },
    ])
    unmount()
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung erfassen'))
    enter('Durchgeführte Arbeit', 'Schrauben geprüft')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[1]?.[0]).toMatchObject([
      {
        data: { service: { event: { taskIds: [], description: 'Schrauben geprüft' } } },
      },
    ])
  })

  it('records work for a day without a time', () => {
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung erfassen'))
    enter('Durchgeführte Arbeit', 'Geputzt')
    enter('Zeitpunkt', 'dateOnly')
    enter('Datum', '2025-01-10')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([{ at: '2025-01-09T23:00:00.000Z' }])
  })

  it('leads from the form of a task to its removal', () => {
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(screen.getAllByRole('button', { name: 'Bearbeiten' })[0])
    fireEvent.click(dialog().getByRole('button', { name: 'Aufgabe löschen' }))
    expect(screen.getByRole('dialog', { name: 'Aufgabe löschen' })).toBeInTheDocument()
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([{ kind: 'cancel', supersedes: task.operationId }])
  })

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

  it('writes a new measurement series and zero reading as an ordered atomic batch', () => {
    render(<WorkshopMaintenance {...props} tab="measurements" />)
    fireEvent.click(button('Messwert erfassen'))
    enter('Messgröße', 'Profil')
    enter('Einheit', 'mm')
    enter('Messwert in mm', '0')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { ref: 'measurementSeries', data: { service: { series: { name: 'Profil', unit: 'mm' } } } },
      { data: { service: { point: { seriesId: 'measurementSeries', value: 0 } } } },
    ])
  })

  it('takes a reading and a wear limit with a decimal comma', () => {
    render(<WorkshopMaintenance {...props} tab="measurements" />)
    fireEvent.click(button('Messwert erfassen'))
    enter('Messgröße', 'Längung')
    enter('Einheit', '%')
    enter('Verschleißgrenze (optional)', '0,75')
    enter('Messwert in %', '0,4')
    expect(dialog().getByLabelText('Messwert in %')).toHaveAttribute('inputmode', 'decimal')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { data: { service: { series: { name: 'Längung', limit: 0.75 } } } },
      { data: { service: { point: { value: 0.4 } } } },
    ])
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

  it.each([null, '2025-01-21T08:12:00Z'])(
    'corrects a reading with its effective series and handles the changed activity boundary (%s)',
    current => {
      const duplicate = { kind: 'part', id: 'duplicate' }
      const point = { ...reading('point', start, 1, 0.3), target, seriesId: 'old-series' }
      const anchor = { activityId: 'old-ride', boundary: 'end' as const }
      const operation = {
        id: point.operationId!,
        requestId: 'batch',
        kind: 'service',
        version: 1,
        source: 'manual',
        order: 1,
        sequence: 10,
        at: start,
        target: duplicate,
        editTarget: target,
        data: { service: { point: { seriesId: 'old-series', value: 0.25 } } },
        editData: { anchor, service: { point: { seriesId: series.id, value: 0.3 } } },
      }
      recorded.view = {
        operations: [operation],
        measurementSeries: { [series.id]: series },
        anchorIssues: [
          {
            key: 'anchor',
            code: 'activity_time_changed',
            target,
            severity: 'warning',
            parameters: { operationId: operation.id, ...anchor, at: start, current },
          },
        ],
      }
      render(<EditorDialog editor={{ kind: 'point', target, point }} props={props} onClose={vi.fn()} />)
      expect(dialog().getByLabelText('Messwert in %')).toHaveValue('0,3')
      expect(dialog().getByText(/löst den veralteten Aktivitätsbezug/)).toBeVisible()
      if (current) {
        enter('Zeitpunkt', 'after')
        enter('Aktivität', anchor.activityId)
      }
      enter('Messwert in %', '0,32')
      fireEvent.click(button('Änderungen prüfen'))
      const [change] = onReview.mock.calls[0][0]
      expect(change).toMatchObject({
        supersedes: operation.id,
        target,
        at: current ?? start,
        data: { service: { point: { seriesId: series.id, value: 0.32 } } },
      })
      if (current) expect(change.data).toHaveProperty('anchor', anchor)
      else expect(change.data).not.toHaveProperty('anchor.activityId')
    },
  )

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

  it('clears a pending maintenance draft when the account changes', () => {
    render(<WorkshopMaintenance {...props} />)
    fireEvent.click(button('Wartung planen'))
    enter('Name der Aufgabe', 'Entwurf des ersten Kontos')
    act(() => {
      owner.mockReturnValue('second-owner')
      resetAuthSession()
    })
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.click(button('Wartung planen'))
    expect(dialog().getByLabelText('Name der Aufgabe')).toHaveValue('')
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
const notice = (overrides: Partial<Notice> & Pick<Notice, 'id' | 'kind' | 'state'>): Notice => ({
  target: gear,
  gearId: gear.id,
  ...overrides,
})
const board = (rows: Notice[], counts: Partial<NoticePage['counts']> = {}): NoticePage => ({
  counts: { ...countNotices(rows), ...counts },
  matches: rows.length,
  rows,
})
const listed = (name: string) => screen.queryByText(name, { exact: true })
const careItem = (id: string) => document.querySelector<HTMLElement>(`[data-care-id="${id}"]`)
const rotationView = vi.fn<(context: CareRotationContext) => React.ReactNode>(() => <p>Rotationsansicht</p>)

describe('Workshop combined care view', () => {
  beforeEach(() => rotationView.mockClear())

  it('offers the rotation tab only with a rotation view and reaches every tab by keyboard', async () => {
    const user = userEvent.setup()
    const onTabChange = vi.fn()
    const { unmount } = render(<WorkshopMaintenance {...props} rows={[careRow()]} />)
    expect(screen.queryByRole('button', { name: 'Kettenrotation' })).toBeNull()
    unmount()
    render(<WorkshopMaintenance {...props} rows={[careRow()]} rotation={rotationView} onTabChange={onTabChange} />)
    const nav = within(screen.getByRole('navigation', { name: 'Wartungsplan' }))
    const tabs = nav.getAllByRole('button').map(item => item.textContent)
    expect(tabs).toEqual(['Aufgaben', 'Messungen', 'Protokoll', 'Kettenrotation'])
    // On a phone the tabs wrap instead of lying out of view.
    expect(screen.getByRole('navigation', { name: 'Wartungsplan' })).toHaveClass('flex-wrap')
    expect(rotationView).not.toHaveBeenCalled()
    nav.getByRole('button', { name: 'Aufgaben' }).focus()
    await user.tab()
    expect(nav.getByRole('button', { name: 'Messungen' })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(nav.getByRole('button', { name: 'Messungen' })).toHaveAttribute('aria-current', 'page')
    await user.tab()
    await user.tab()
    expect(nav.getByRole('button', { name: 'Kettenrotation' })).toHaveFocus()
    await user.keyboard(' ')
    expect(onTabChange).toHaveBeenLastCalledWith('rotation')
    expect(screen.getByText('Rotationsansicht')).toBeInTheDocument()
    expect(nav.getByRole('button', { name: 'Kettenrotation' })).toHaveAttribute('aria-current', 'page')
    expect(screen.queryByRole('radiogroup', { name: 'Aufgaben filtern' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Wartung erfassen' })).toBeNull()
  })

  it('falls back to the task tab when the rotation tab is requested without a rotation view', () => {
    render(<WorkshopMaintenance {...props} rows={[careRow()]} tab="rotation" />)
    expect(screen.getByRole('radiogroup', { name: 'Aufgaben filtern' })).toBeInTheDocument()
    expect(listed('Kette prüfen')).toBeInTheDocument()
  })

  it('leaves out filter chips that would all count zero', () => {
    render(<WorkshopMaintenance {...props} rows={[]} notices={board([])} />)
    expect(screen.queryByRole('radiogroup', { name: 'Aufgaben filtern' })).toBeNull()
  })

  it('offers only filters with a match, each with the count of the notice board', () => {
    const onFilterChange = vi.fn()
    render(
      <WorkshopMaintenance
        {...props}
        rows={[careRow()]}
        notices={board([], { open: 4, measurements: 1, rotations: 2, unclear: 1, all: 6, due: 4, current: 1 })}
        onFilterChange={onFilterChange}
      />,
    )
    const chips = within(screen.getByRole('radiogroup', { name: 'Aufgaben filtern' })).getAllByRole('radio')
    // The rotation notices count although the task rows hold one due task only.
    expect(chips.map(chip => chip.textContent)).toEqual([
      'Alle · 6',
      'Offen · 4',
      'Jetzt fällig · 4',
      'Messhinweise · 1',
      'Stand klären · 1',
    ])
    expect(chips[0]).toHaveAttribute('aria-checked', 'true')
    fireEvent.click(chips[2])
    expect(onFilterChange).toHaveBeenCalledWith('due')
    expect(chips[2]).toHaveAttribute('aria-checked', 'true')
  })

  it('keeps list and counts of the last filter while the next one loads and offers the way back', () => {
    const onFilterChange = vi.fn()
    const due = notice({ id: 'overdue-task', kind: 'task', state: 'due', task: status('overdue-task', 'due') })
    const view = (extra: Partial<MaintenanceProps>) => (
      <WorkshopMaintenance {...props} rows={[careRow()]} onFilterChange={onFilterChange} {...extra} />
    )
    const { rerender } = render(view({ notices: board([due], { unclear: 1, all: 3 }) }))
    rerender(view({ filter: 'unclear', loading: true, listStatus: <p role="status">Wartungsplan wird geladen …</p> }))
    expect(screen.getByRole('status')).toHaveTextContent('Wartungsplan wird geladen …')
    expect(screen.getByRole('radio', { name: 'Jetzt fällig · 1' })).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: 'Stand klären · 1' })).toHaveAttribute('aria-checked', 'true')
    expect(listed('Kette prüfen')).toBeInTheDocument()
    rerender(view({ filter: 'unclear', notices: { ...board([]), counts: board([due]).counts } }))
    expect(listed('Kette prüfen')).toBeNull()
    expect(screen.getByText('Keine Aufgabe passt zu diesem Filter.')).toBeInTheDocument()
    fireEvent.click(button('Alle Aufgaben anzeigen'))
    expect(onFilterChange).toHaveBeenLastCalledWith('all')
  })

  it('says that nothing is due, keeps open questions apart from what comes next and lists stock last', () => {
    const spare: CareRow = {
      name: 'Ersatzkette',
      target: { kind: 'part', id: 'spare' },
      today: { state: 'stored' },
      care: {
        ...care,
        definitions: [{ ...task, id: 'stock-task', name: 'Lagerkette prüfen' }],
        tasks: [status('stock-task', 'overdue')],
      },
    }
    const definitions = ['next', 'question', 'soon'].map(id => ({ ...task, id, name: id }))
    const tasks = [status('next', 'current'), status('question', 'unclear'), status('soon', 'dueSoon')]
    render(<WorkshopMaintenance {...props} rows={[spare, careRow({ definitions, tasks })]} />)
    expect(screen.getByText('An genutzter Ausrüstung ist heute nichts fällig')).toBeInTheDocument()
    const headings = screen.getAllByRole('heading', { level: 4 }).map(item => item.textContent)
    expect(headings).toEqual(['Stand klären · 1', 'Als Nächstes · 2', 'Im Lager · 1'])
    const order = [...document.querySelectorAll<HTMLElement>('[data-care-id]')].map(item => item.dataset.careId)
    expect(order).toEqual(['question', 'soon', 'next', 'stock-task'])
  })

  it('groups tasks under state headings with their counts and fills the action only for due tasks', () => {
    render(<WorkshopMaintenance {...props} rows={[careRow()]} />)
    expect(screen.getByRole('heading', { name: 'Jetzt fällig' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Als Nächstes · 1' })).toBeInTheDocument()
    const due = within(listed('Kette prüfen')!.closest('li') as HTMLElement)
    const current = within(listed('Bremsen prüfen')!.closest('li') as HTMLElement)
    expect(due.getByRole('button', { name: 'Erledigung erfassen: Kette prüfen' })).toHaveClass('bg-accent-DEFAULT')
    expect(current.getByRole('button', { name: 'Erledigung erfassen: Bremsen prüfen' })).not.toHaveClass(
      'bg-accent-DEFAULT',
    )
    expect(current.getByRole('button', { name: 'Bearbeiten' })).toBeInTheDocument()
    expect(current.getByRole('button', { name: 'Löschen' })).toBeInTheDocument()
  })

  it('lists a reached wear limit with the tasks that are due now', () => {
    const wear = notice({ id: chainWear, kind: 'measurement', state: 'wearLimit', name: 'Längung' })
    render(<WorkshopMaintenance {...props} rows={[careRow()]} notices={board([wear])} />)
    const headings = screen.getAllByRole('heading', { level: 4 }).map(item => item.textContent)
    expect(headings).toEqual(['Jetzt fällig', 'Als Nächstes · 1'])
  })

  it('lists what has used the larger share of its limit first, then the earlier date', () => {
    const used = (id: string, metric: 'distance_m' | 'elapsed_days', minimum: number, limit: number, dueAt?: string) =>
      ({
        ...status(id, 'current'),
        dueAt,
        conditions: [
          { metric, limit, minimum, value: minimum, remaining: limit - minimum, state: 'current', certainty: 'exact' },
        ],
      }) as TaskStatus
    const tasks = [
      used('later', 'elapsed_days', 0, 90, '2025-04-21T00:00:00Z'),
      used('sooner', 'elapsed_days', 0, 60, '2025-03-22T00:00:00Z'),
      used('half', 'distance_m', 250000, 500000),
      { ...status('dated', 'current'), primary: -1, dueAt: '2025-02-01T00:00:00Z' },
    ]
    const definitions = tasks.map(({ id }) => taskAt(id, id))
    const { unmount } = render(<WorkshopMaintenance {...props} rows={[careRow({ definitions, tasks })]} />)
    const order = () => [...document.querySelectorAll<HTMLElement>('[data-care-id]')].map(item => item.dataset.careId)
    expect(order()).toEqual(['half', 'sooner', 'later', 'dated'])
    unmount()
  })

  it('lists tasks as retired wherever the server says that nothing is due any more', () => {
    const tasks = [status('overdue-task', 'overdue')]
    const definitions = [taskAt('overdue-task', 'Kette prüfen')]
    const row = { ...careRow({ definitions, tasks }), today: { state: 'mounted', reminders: false } } as CareRow
    render(<WorkshopMaintenance {...props} rows={[row]} />)
    expect(screen.getAllByRole('heading', { level: 4 }).map(item => item.textContent)).toEqual(['Ausgemustert · 1'])
    expect(screen.getByText('Heute ist nichts fällig')).toBeInTheDocument()
  })

  it('says how much of what is due lies in stock', () => {
    const due = ['bike', 'shelf'].map(id =>
      notice({ id, kind: 'task', state: 'due', name: id, stored: id === 'shelf' }),
    )
    render(<WorkshopMaintenance {...props} rows={[]} notices={board(due)} />)
    expect(screen.getByRole('radio', { name: 'Jetzt fällig · 2 (1 im Lager)' })).toBeInTheDocument()
  })

  it('takes a reading from a reached wear limit in the plan', () => {
    const latest = reading('worn', since, 1, 0.6)
    const wear = notice({
      id: series.id,
      kind: 'measurement',
      state: 'wearLimit',
      name: 'Längung',
      measurement: measurement(latest, true),
    })
    render(<WorkshopMaintenance {...props} rows={[careRow()]} notices={board([wear])} />)
    fireEvent.click(button('Messwert erfassen'))
    expect(dialog().getByLabelText('Messreihe')).toHaveValue(series.id)
  })

  it('counts the tasks of the plan independently of the filter', () => {
    const rotation = notice({
      id: 'rotation-a',
      kind: 'rotation',
      state: 'due',
      name: 'Kettenwechsel',
      rotation: {
        id: 'rotation-a',
        target: gear,
        metric: 'distance_m',
        limit: 500000,
        minimum: 500000,
        complete: true,
      },
    })
    const wear = notice({ id: chainWear, kind: 'measurement', state: 'wearLimit', name: 'Längung' })
    const unclearTask = notice({ id: 'unclear-task', kind: 'task', state: 'unclear', name: 'Federgabel warten' })
    const warning = notice({ id: 'soon-task', kind: 'task', state: 'dueSoon', name: 'Einsätze zählen' })
    const rows = [rotation, wear, unclearTask, warning]
    const all = board(rows)
    const view = (filter: string, matches: Notice[]) => (
      <WorkshopMaintenance
        {...props}
        rows={[]}
        notices={{ ...all, matches: matches.length, rows: matches }}
        filter={filter as never}
      />
    )
    const { rerender } = render(view('all', rows))
    for (const name of ['Jetzt fällig · 2', 'Bald fällig · 1', 'Stand klären · 1'])
      expect(screen.getByRole('radio', { name })).toBeInTheDocument()
    expect(screen.queryByText(/jetzt fällig/)).toBeNull()
    for (const name of ['Kettenwechsel', 'Längung', 'Federgabel warten', 'Einsätze zählen']) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument()
    }
    rerender(view('due', [rotation, wear]))
    expect(screen.getByRole('button', { name: 'Kettenwechsel' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Längung' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Federgabel warten' })).toBeNull()
    rerender(view('measurement', [wear]))
    expect(screen.getByRole('button', { name: 'Längung' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Kettenwechsel' })).toBeNull()
    expect(screen.queryByText('Keine Aufgaben in dieser Auswahl.')).toBeNull()
    rerender(view('unclear', [unclearTask]))
    expect(screen.getByRole('button', { name: 'Federgabel warten' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Einsätze zählen' })).toBeNull()
    for (const name of ['Jetzt fällig · 2', 'Bald fällig · 1', 'Stand klären · 1'])
      expect(screen.getByRole('radio', { name })).toBeInTheDocument()
    expect(screen.queryByText(/jetzt fällig/)).toBeNull()
  })
})

const chainWear = 'chain-reading'

describe('Workshop care view notice focus', () => {
  beforeEach(() => rotationView.mockClear())

  it('follows a rotation notice to the rotation tab and hands the view the focused group', () => {
    const rotation = notice({
      id: 'rotation-a',
      kind: 'rotation',
      state: 'due',
      name: 'Kettenwechsel',
      rotation: {
        id: 'rotation-a',
        target: gear,
        metric: 'distance_m',
        limit: 500000,
        minimum: 500000,
        complete: true,
      },
    })
    render(<WorkshopMaintenance {...props} rows={[]} rotation={rotationView} notices={board([rotation])} />)
    fireEvent.click(screen.getByRole('button', { name: 'Kettenwechsel' }))
    expect(rotationView).toHaveBeenLastCalledWith(expect.objectContaining({ focusId: 'rotation-a' }))
    expect(screen.getByText('Rotationsansicht')).toBeInTheDocument()
    fireEvent.click(button('Aufgaben'))
    fireEvent.click(button('Kettenrotation'))
    expect(rotationView).toHaveBeenLastCalledWith(expect.objectContaining({ focusId: undefined }))
  })

  it('hands a rotation notice to the page when the plan has no rotation tab', () => {
    const onRotationNotice = vi.fn()
    const rotation = notice({ id: 'rotation-a', kind: 'rotation', state: 'due', name: 'Kettenwechsel' })
    render(<WorkshopMaintenance {...props} rows={[]} notices={board([rotation])} onRotationNotice={onRotationNotice} />)
    fireEvent.click(screen.getByRole('button', { name: 'Kettenwechsel' }))
    expect(onRotationNotice).toHaveBeenCalledWith(rotation)
  })

  it('follows a measurement notice to its series and keeps the chosen filter for the way back', () => {
    const wear = notice({
      id: series.id,
      kind: 'measurement',
      state: 'wearLimit',
      measurement: measurement(undefined, true),
    })
    const row = careRow({ measurements: [measurement(reading('now', '2025-03-01T08:00:00Z', 1, 0.5), true)] })
    render(<WorkshopMaintenance {...props} rows={[row]} notices={board([wear])} />)
    fireEvent.click(screen.getByRole('radio', { name: /^Offen/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Längung' }))
    expect(button('Messungen')).toHaveAttribute('aria-current', 'page')
    expect(careItem(series.id)).toHaveFocus()
    fireEvent.click(button('Aufgaben'))
    expect(screen.getByRole('radio', { name: /^Offen/ })).toHaveAttribute('aria-checked', 'true')
    expect(listed('Bremsen prüfen')).toBeNull()
    expect(listed('Kette prüfen')).toBeInTheDocument()
  })

  it('shows a followed task despite a contradicting filter and restores the filter without it', () => {
    const view = (focusId?: string, filter: 'due' | 'measurement' = 'due') => (
      <WorkshopMaintenance {...props} rows={[careRow()]} filter={filter} focusId={focusId} />
    )
    const { rerender } = render(view())
    expect(listed('Kette prüfen')).toBeInTheDocument()
    expect(listed('Bremsen prüfen')).toBeNull()
    rerender(view('current-task'))
    expect(listed('Bremsen prüfen')).toBeInTheDocument()
    expect(careItem('current-task')).toHaveFocus()
    rerender(view())
    expect(listed('Bremsen prüfen')).toBeNull()
    expect(screen.getByRole('radio', { name: /^Jetzt fällig/ })).toHaveAttribute('aria-checked', 'true')
    rerender(view(undefined, 'measurement'))
    expect(listed('Kette prüfen')).toBeNull()
    rerender(view('current-task', 'measurement'))
    expect(listed('Bremsen prüfen')).toBeInTheDocument()
    expect(listed('Kette prüfen')).toBeNull()
  })

  it('keeps a followed notice in the list of notices outside the loaded rows', () => {
    const wear = notice({ id: 'elsewhere', kind: 'measurement', state: 'wearLimit', name: 'Profil' })
    const { rerender } = render(<WorkshopMaintenance {...props} rows={[]} notices={board([wear])} filter="unclear" />)
    expect(screen.queryByRole('button', { name: 'Profil' })).toBeNull()
    rerender(<WorkshopMaintenance {...props} rows={[]} notices={board([wear])} filter="unclear" focusId="elsewhere" />)
    expect(screen.getByRole('button', { name: 'Profil' })).toBeInTheDocument()
  })

  it('limits a filtered list to the tasks the server found', () => {
    const definitions = ['found', 'missed'].map(id => ({ ...task, id, name: id }))
    const tasks = definitions.map(({ id }) => status(id, 'due'))
    const found = notice({ id: 'found', kind: 'task', state: 'due', task: tasks[0] })
    const view = (focusId?: string) => (
      <WorkshopMaintenance
        {...props}
        rows={[careRow({ definitions, tasks })]}
        notices={board([found])}
        filter="due"
        onFilterChange={vi.fn()}
        focusId={focusId}
      />
    )
    const { rerender } = render(view())
    expect(listed('found')).toBeInTheDocument()
    expect(listed('missed')).toBeNull()
    rerender(view('missed'))
    expect(listed('missed')).toBeInTheDocument()
  })

  it('replaces the lists with the list status', () => {
    render(
      <WorkshopMaintenance
        {...props}
        rows={[careRow()]}
        rotation={rotationView}
        listStatus={<p>Laden fehlgeschlagen</p>}
      />,
    )
    for (const tab of ['Aufgaben', 'Messungen', 'Protokoll']) {
      fireEvent.click(button(tab))
      expect(screen.getByText('Laden fehlgeschlagen')).toBeInTheDocument()
      expect(listed('Kette prüfen')).toBeNull()
    }
    fireEvent.click(button('Kettenrotation'))
    expect(screen.queryByText('Laden fehlgeschlagen')).toBeNull()
  })
})

describe('Workshop care view readings', () => {
  const marchLatest = reading('march', '2025-03-01T08:00:00Z', 2, 0.45)
  const january = reading('january', '2025-01-10T08:00:00Z', 1, 0.3)
  const backDated = reading('back-dated', '2025-02-01T08:00:00Z', 3, 0.2)
  const shownReading = () => {
    const item = careItem(series.id) as HTMLElement
    const time = item.querySelector('time') as HTMLTimeElement
    return { value: time.previousElementSibling?.textContent, at: time.dateTime }
  }

  it('keeps the newest reading when an older one is entered afterwards', () => {
    const row = careRow({ measurements: [measurement(marchLatest, false)] })
    const { rerender } = render(
      <WorkshopMaintenance {...props} rows={[row]} tab="measurements" points={[january, marchLatest, backDated]} />,
    )
    expect(shownReading()).toEqual({ value: '0,45 %', at: marchLatest.at })
    expect(screen.getByText('3 Messwerte')).toBeInTheDocument()
    rerender(
      <WorkshopMaintenance
        {...props}
        rows={[careRow({ measurements: null })]}
        tab="measurements"
        points={[january, marchLatest, backDated]}
      />,
    )
    expect(shownReading()).toEqual({ value: '0,45 %', at: marchLatest.at })
  })

  it('shows a measured zero, an empty series, and no reading the server no longer counts as valid', () => {
    const zero = reading('zero', '2025-03-02T08:00:00Z', 1, 0)
    const view = (latest: ServicePoint | undefined, points: ServicePoint[]) => (
      <WorkshopMaintenance
        {...props}
        rows={[careRow({ measurements: [measurement(latest, false)] })]}
        tab="measurements"
        points={points}
      />
    )
    const { rerender } = render(view(undefined, []))
    expect(screen.getByText('Noch keine Messwerte erfasst.')).toBeInTheDocument()
    rerender(view(zero, [zero]))
    expect(shownReading().value).toBe('0 %')
    rerender(view(undefined, [january]))
    expect(screen.getByText('Noch keine Messwerte erfasst.')).toBeInTheDocument()
  })

  it('flags the limit only while the latest valid reading is at or beyond it', () => {
    const atLimit = reading('limit', '2025-03-03T08:00:00Z', 4, 0.5)
    const corrected = { ...atLimit, value: 0.4 }
    const view = (latest: ServicePoint, warning: boolean) => (
      <WorkshopMaintenance
        {...props}
        rows={[careRow({ measurements: [measurement(latest, warning)] })]}
        tab="measurements"
        points={[latest]}
      />
    )
    const { rerender } = render(view(atLimit, true))
    expect(screen.getByText('Verschleißgrenze erreicht')).toBeInTheDocument()
    expect(screen.getByText('Hinweis ab 0,5 %')).toBeInTheDocument()
    rerender(view(corrected, false))
    expect(screen.queryByText('Verschleißgrenze erreicht')).toBeNull()
    expect(shownReading().value).toBe('0,4 %')
  })

  it('lists warned series first', () => {
    const other: ServiceSeries = {
      ...series,
      id: 'tread',
      key: 'tread',
      name: 'Profil',
      unit: 'mm',
      direction: 'decreasing',
    }
    const row = careRow({
      series: [other, series],
      measurements: [measurement(undefined, false), { ...measurement(marchLatest, true) }],
    })
    render(<WorkshopMaintenance {...props} rows={[row]} tab="measurements" />)
    const order = Array.from(document.querySelectorAll('[data-care-id]')).map(item => item.getAttribute('data-care-id'))
    expect(order).toEqual([series.id, 'tread'])
  })
})

describe('Workshop care view measurement presets and hosted editors', () => {
  const preset = { name: 'Längung', key: 'chain_elongation', unit: '%', direction: 'increasing', limit: 0.5 } as const
  const measure = (seriesId?: string) => (context: CareRotationContext) => (
    <button type="button" onClick={() => context.edit({ kind: 'point', target: gear, seriesId, preset })}>
      Längung erfassen
    </button>
  )

  it('opens a reading for a missing series with the preset and stores a zero under the stable key', () => {
    render(
      <WorkshopMaintenance
        {...props}
        rows={[careRow({ series: null, measurements: null })]}
        rotation={measure()}
        tab="rotation"
      />,
    )
    fireEvent.click(button('Längung erfassen'))
    expect(dialog().getByLabelText('Messgröße')).toHaveValue('Längung')
    expect(dialog().getByLabelText('Einheit')).toHaveValue('%')
    expect(dialog().getByLabelText('Verschleißrichtung')).toHaveValue('increasing')
    expect(dialog().getByLabelText('Verschleißgrenze (optional)')).toHaveValue('0,5')
    enter('Messwert in %', '0')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      {
        ref: 'measurementSeries',
        data: { service: { series: { key: 'chain_elongation', unit: '%', direction: 'increasing', limit: 0.5 } } },
      },
      { data: { service: { point: { seriesId: 'measurementSeries', value: 0 } } } },
    ])
  })

  it('adds a reading to the existing series of the same key instead of creating another', () => {
    render(<WorkshopMaintenance {...props} rows={[careRow()]} rotation={measure()} tab="rotation" />)
    fireEvent.click(button('Längung erfassen'))
    expect(dialog().getByLabelText('Messreihe')).toHaveValue(series.id)
    enter('Messwert in %', '0.4')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toHaveLength(1)
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { data: { service: { point: { seriesId: series.id, value: 0.4 } } } },
    ])
  })

  it('names a missing wear limit in the list and beside a new reading, with the way to set one', () => {
    const open = { ...series, limit: undefined }
    render(<WorkshopMaintenance {...props} rows={[careRow({ series: [open] })]} tab="measurements" />)
    const item = within(careItem(series.id) as HTMLElement)
    expect(item.getByText(/Ohne Verschleißgrenze/)).toBeInTheDocument()
    fireEvent.click(item.getByRole('button', { name: 'Messwert erfassen' }))
    expect(dialog().getByText(/^Diese Messreihe hat keine Verschleißgrenze/)).toBeInTheDocument()
    enter('Zeitpunkt', 'dateOnly')
    fireEvent.click(button('Abbrechen'))
    fireEvent.click(item.getByRole('button', { name: 'Grenze festlegen' }))
    expect(dialog().getByLabelText('Verschleißgrenze (optional)')).toHaveValue('')
  })

  it('says why nothing can be entered when the chosen part is missing', () => {
    render(<EditorDialog editor={{ kind: 'event', target }} props={{ ...props, rows: [] }} onClose={vi.fn()} />)
    expect(dialog().getByRole('alert')).toHaveTextContent('Dieses Teil ist hier nicht verfügbar.')
    expect(dialog().queryByRole('combobox')).toBeNull()
    expect(dialog().getByRole('button', { name: 'Abbrechen' })).toBeInTheDocument()
  })
})

describe('Workshop care view with an earlier reminder', () => {
  const old: ServiceTask = { ...task, id: 'legacy:worn', operationId: undefined, unknownStart: true }
  const oldStatus: TaskStatus = {
    ...status('legacy:worn', 'unclear'),
    target,
    reported: 'overdue',
    conditions: [
      {
        metric: 'distance_m',
        limit: 500000,
        state: 'unclear',
        value: 0,
        minimum: 0,
        remaining: 500000,
        complete: false,
        certainty: 'minimum',
        historyGap: true,
        missingReadings: 0,
        source: 'activities',
        reported: { value: 620000, state: 'overdue' },
      },
    ],
  }
  const oldRow: CareRow = { ...row, care: { ...care, definitions: [old], tasks: [oldStatus] } }

  it('keeps the reminder among the open tasks and offers to clarify it', () => {
    render(<WorkshopMaintenance {...props} rows={[oldRow]} filter="open" />)
    const item = within(careItem(old.id) as HTMLElement)
    expect(item.getByText('Nach altem Stand überfällig')).toBeInTheDocument()
    expect(item.getByText(/Deine früheren Einträge nennen 620/)).toBeInTheDocument()
    fireEvent.click(item.getByRole('button', { name: 'Stand klären: Kette reinigen' }))
    // The start has to be named; nothing is confirmed by default.
    expect(button('Änderungen prüfen')).toBeDisabled()
    expect(dialog().getByRole('checkbox', { name: 'Beginn ist noch unbekannt' })).not.toBeChecked()
  })

  it('allows work before takeover only when every selected task has an open start', () => {
    const dated = { ...task, name: 'Kette prüfen', startStated: true }
    const rows = [{ ...row, care: { ...care, definitions: [old, dated] } }]
    render(<WorkshopMaintenance {...props} rows={rows} />)
    fireEvent.click(button('Wartung erfassen'))
    enterStart()
    fireEvent.click(dialog().getByRole('checkbox', { name: old.name }))
    const explicit = dialog().getByRole('checkbox', { name: dated.name })
    fireEvent.click(explicit)
    expect(button('Änderungen prüfen')).toBeDisabled()
    fireEvent.click(explicit)
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.lastCall?.[0]).toMatchObject([
      { at: enteredStart, data: { service: { event: { taskIds: [old.id] } } } },
    ])
  })

  it('lets the first imported service move its derived start but respects an explicit start', () => {
    const event: ServiceEvent = { id: 'initial', legacy: true, order: -1, target, at: start, taskIds: [old.id] }
    for (const stated of [true, false]) {
      const definition = { ...old, unknownStart: false, startStated: stated }
      const rows = [{ ...row, care: { ...care, definitions: [definition] } }]
      const form = render(
        <EditorDialog editor={{ kind: 'event', target, event }} props={{ ...props, rows }} onClose={vi.fn()} />,
      )
      enterStart()
      fireEvent.click(button('Änderungen prüfen'))
      if (stated) expect(onReview).not.toHaveBeenCalled()
      else
        expect(onReview.mock.lastCall?.[0]).toMatchObject([
          { at: enteredStart, data: { service: { legacy: { id: event.id }, event: { taskIds: [old.id] } } } },
        ])
      form.unmount()
    }
  })

  it('keeps an event-derived start open on rename but records a deliberate start', () => {
    const derived = { ...old, unknownStart: false }
    const rows = [{ ...row, care: { ...care, definitions: [derived] } }]
    render(<WorkshopMaintenance {...props} rows={rows} />)
    fireEvent.click(button('Bearbeiten'))
    enter('Name der Aufgabe', 'Kette tauschen')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.lastCall?.[0][0].data).toMatchObject({
      service: { task: { start, unknownStart: true }, legacy: { id: 'worn' } },
    })
    enterStart()
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.lastCall?.[0][0].data).toMatchObject({
      service: { task: { start: enteredStart, startStated: true, unknownStart: undefined } },
    })
  })

  it('leaves the start open when another field of the task is changed', () => {
    render(<WorkshopMaintenance {...props} rows={[oldRow]} />)
    fireEvent.click(within(careItem(old.id) as HTMLElement).getByRole('button', { name: 'Bearbeiten' }))
    enter('Name der Aufgabe', 'Kette tauschen')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([
      { data: { service: { task: { name: 'Kette tauschen', start, unknownStart: true }, legacy: { id: 'worn' } } } },
    ])
  })
})

describe('Workshop care plan wording', () => {
  const part = { kind: 'part', id: 'pads' }
  const forecast = (taskId: string, patch: Partial<TaskForecast>): TaskForecast => ({
    taskId,
    asOf: '2025-01-21T00:00:00Z',
    from: '2024-10-23T00:00:00Z',
    throughExclusive: '2025-01-21T00:00:00Z',
    active: true,
    eligibleDays: 90,
    uses: 0,
    missingDays: 0,
    missingUses: 0,
    estimated: false,
    ...patch,
  })
  const partTask = (id: string, name: string, metric: 'distance_m' | 'elapsed_days'): ServiceTask => ({
    ...task,
    id,
    name,
    target: part,
    conditions: [{ metric, limit: 100 }],
  })
  const partStatus = (id: string, state: TaskStatus['state'], dueAt?: string): TaskStatus => ({
    id,
    target: part,
    oneOff: false,
    since,
    state,
    primary: 0,
    dueAt,
  })

  it('tells reminders of one name apart by place and equipment and says where they come from', () => {
    const tyre = (id: string, position: string, key?: string): CareRow => ({
      name: 'Allroundreifen',
      target: { kind: 'part', id },
      today: { gearId: 'bike', position } as CareRow['today'],
      care: { ...care, definitions: [{ ...task, id: `${id}-check`, name: 'Prüfen', key }] } as CareRow['care'],
    })
    const wear = notice({
      id: 'pads-wear',
      kind: 'measurement',
      state: 'wearLimit',
      name: 'Belagstärke',
      target: { kind: 'part', id: 'pads' },
      targetName: 'Bremsbelag',
      gearName: 'Alltagsrad',
      measurement: {
        id: 'pads-wear',
        target: { kind: 'part', id: 'pads' },
        key: 'pads',
        unit: 'mm',
        direction: 'decreasing',
        limit: 1,
        latest: { id: 'reading', seriesId: 'pads-wear', at: start, order: 1, value: 0.8 },
        warning: true,
      },
    })
    render(
      <WorkshopMaintenance
        {...props}
        rows={[{ name: 'Alltagsrad', target: gear }, tyre('a', 'tire_front', 'inspect'), tyre('b', 'tire_rear')]}
        notices={{ counts: countNotices([wear]), matches: 1, rows: [wear] }}
      />,
    )
    expect(careItem('a-check')?.textContent).toMatch(/Vorderreifen · Alltagsrad.*Aus den Vorgaben/)
    expect(careItem('b-check')?.textContent).toMatch(/Hinterreifen · Alltagsrad/)
    expect(careItem('b-check')?.textContent).not.toContain('Aus den Vorgaben')
    expect(button('Belagstärke').closest('li')?.textContent).toMatch(
      /Bremsbelag.*Alltagsrad.*0,8 mm · Hinweis bei 1 mm oder weniger/,
    )
  })

  it('explains a missing forecast, shows a calendar deadline once and names the equipment in the log', () => {
    const pads: CareRow = {
      name: 'Beläge',
      target: part,
      today: { gearId: 'bike' } as CareRow['today'],
      care: {
        definitions: [
          partTask('idle', 'Beläge prüfen', 'distance_m'),
          partTask('resting', 'Beläge tauschen', 'distance_m'),
          partTask('calendar', 'Beläge reinigen', 'elapsed_days'),
        ],
        tasks: [
          partStatus('idle', 'current'),
          partStatus('resting', 'current'),
          partStatus('calendar', 'current', '2025-03-01T00:00:00Z'),
        ],
        forecasts: [
          forecast('idle', { conditions: [{ metric: 'distance_m', dailyRate: 0 }] }),
          forecast('resting', { active: false, conditions: [{ metric: 'distance_m', dailyRate: 2000 }] }),
          forecast('calendar', {
            dueAt: '2025-03-01T00:00:00Z',
            conditions: [{ metric: 'elapsed_days', dailyRate: 0, dueAt: '2025-03-01T00:00:00Z' }],
          }),
        ],
        series: null,
        measurements: null,
      },
    }
    const bike: CareRow = { name: 'Alltagsrad', target: gear }
    const event: ServiceEvent = { id: 'pads-work', operationId: 'pads-work', order: 1, target: part, at: start }
    const { unmount } = render(<WorkshopMaintenance {...props} rows={[bike, pads]} events={[event]} tab="log" />)
    expect(within(careItem('pads-work') as HTMLElement).getByText('Alltagsrad')).toBeTruthy()
    unmount()
    render(<WorkshopMaintenance {...props} rows={[bike, pads]} />)
    expect(screen.getByText('Keine Prognose – in den letzten 90 Tagen nicht genutzt')).toBeTruthy()
    expect(screen.getByText('Die Prognose ruht, solange das Ziel nicht aktiv eingesetzt wird.')).toBeTruthy()
    expect(screen.getAllByText(/^Kalenderfrist · /)).toHaveLength(1)
    expect(screen.queryByText('Keine Prognose')).toBeNull()
  })

  it('keeps name, tasks and actions of work on a part that has left the equipment since', () => {
    const bike: CareRow = { name: 'Alltagsrad', target: gear }
    const removed = {
      name: 'Beläge',
      number: 2,
      target: part,
      today: { state: 'stored' },
      care: { ...care, definitions: [partTask('idle', 'Beläge prüfen', 'distance_m')] },
    }
    recorded.view = { operations: [], evidence: [], items: [removed] as unknown as WorkshopView['items'] }
    const event: ServiceEvent = {
      id: 'pads-work',
      operationId: 'pads-work',
      order: 1,
      target: part,
      at: start,
      taskIds: ['idle'],
      notes: 'Notiz',
    }
    render(<WorkshopMaintenance {...props} rows={[bike]} events={[event]} tab="log" />)
    const entry = within(careItem('pads-work') as HTMLElement)
    expect(entry.getByText('Beläge #2')).toBeInTheDocument()
    expect(entry.getAllByText('Beläge prüfen')).toHaveLength(1)
    expect(entry.getByRole('button', { name: 'Löschen' })).toBeInTheDocument()
    fireEvent.click(entry.getByRole('button', { name: 'Bearbeiten' }))
    expect(dialog().getByLabelText('Beläge prüfen')).toBeChecked()
    expect(dialog().getByLabelText('Notizen')).toHaveValue('Notiz')
    fireEvent.click(button('Änderungen prüfen'))
    expect(onReview.mock.calls[0]?.[0]).toMatchObject([{ target: part, supersedes: 'pads-work' }])
  })

  it('names a refill by the work, not by the check it settled', () => {
    const pads: CareRow = {
      name: 'Dichtmilch',
      target: part,
      care: { ...care, definitions: [partTask('idle', 'Füllstand prüfen', 'distance_m')] } as CareRow['care'],
    }
    const refill: ServiceEvent = {
      id: 'op:pads',
      operationId: 'op',
      order: 1,
      target: part,
      at: start,
      taskIds: ['idle'],
      work: 'refill',
    }
    render(<WorkshopMaintenance {...props} rows={[pads]} events={[refill]} tab="log" />)
    expect(careItem('op:pads')?.querySelector('p.font-medium')).toHaveTextContent('Nachfüllen')
    expect(careItem('op:pads')).toHaveTextContent('Füllstand prüfen')
    expect(careItem('op:pads')).not.toHaveTextContent('Wartungseintrag')
  })

  it('shows an estimate as a range under unchanged use and asks for more rides when the basis is thin', () => {
    const pads: CareRow = {
      name: 'Beläge',
      target: part,
      today: { gearId: 'bike' } as CareRow['today'],
      care: {
        definitions: [
          partTask('soon', 'Dämpfer warten', 'distance_m'),
          partTask('thin', 'Beläge prüfen', 'distance_m'),
        ],
        tasks: [partStatus('soon', 'current'), partStatus('thin', 'current')],
        forecasts: [
          forecast('soon', {
            estimated: true,
            dueAt: '2025-03-03T00:00:00Z',
            dueWindow: { from: '2025-03-03T00:00:00Z', through: '2025-03-10T00:00:00Z' },
            conditions: [{ metric: 'distance_m', dailyRate: 2000 }],
          }),
          forecast('thin', {
            eligibleDays: 10,
            uses: 2,
            missingDays: 18,
            missingUses: 3,
            conditions: [{ metric: 'distance_m', dailyRate: 2000 }],
          }),
        ],
        series: null,
        measurements: null,
      },
    }
    render(<WorkshopMaintenance {...props} rows={[{ name: 'Alltagsrad', target: gear }, pads]} />)
    expect(screen.getByText(/^ca\. 0?3\.–10\.0?3\.2025, bei gleichbleibender Nutzung$/)).toBeTruthy()
    expect(screen.getByText('Noch zu wenig Einsätze für eine Schätzung')).toBeTruthy()
    expect(screen.getByText('Für eine Prognose fehlen 18 Tage und 3 Einsätze.')).toBeTruthy()
  })
})
