import { renderHook } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { useCareSummary } from './careSummary'

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

const window = { from: '2027-05-02T22:00:00Z', through: '2027-05-09T22:00:00Z' }
const state = { state: 'mounted', active: true, free: false, reminders: true, gearId: 'bike' } as const

it('names the estimated range of an upcoming notice in the workshop zone', () => {
  const { result } = renderHook(() => useCareSummary('Europe/Berlin'))
  const notice = {
    id: 'service',
    kind: 'task',
    target: { kind: 'part', id: 'shock' },
    state: 'current',
    estimated: true,
    dueAt: window.from,
    dueWindow: window,
  } as const
  expect(result.current.summary(notice).when).toBe('ca. 03.–10.05.2027, bei gleichbleibender Nutzung')
  expect(result.current.summary({ ...notice, state: 'due' }).when).toBeUndefined()
  expect(result.current.summary({ ...notice, estimated: false }).when).toBeUndefined()
})

it('carries the forecast of a part task into its summary', () => {
  const row = {
    target: { kind: 'part', id: 'shock' },
    name: 'Dämpfer',
    typeKey: 'bike.rear_shock',
    review: 'none',
    today: state,
    at: state,
    totals: {},
    lifetime: {},
    care: {
      definitions: [
        {
          id: 'svc',
          name: 'Service',
          start: window.from,
          zone: 'Europe/Berlin',
          target: { kind: 'part', id: 'shock' },
        },
      ],
      tasks: [
        {
          id: 'svc',
          target: { kind: 'part', id: 'shock' },
          oneOff: false,
          since: window.from,
          state: 'current',
          primary: 0,
        },
      ],
      forecasts: [
        {
          taskId: 'svc',
          asOf: window.from,
          from: window.from,
          throughExclusive: window.from,
          active: true,
          eligibleDays: 60,
          uses: 20,
          missingDays: 0,
          missingUses: 0,
          estimated: true,
          dueAt: window.from,
          dueWindow: window,
        },
      ],
      measurements: null,
      series: null,
    },
  } satisfies WorkshopRow
  const { result } = renderHook(() => useCareSummary('Europe/Berlin'))
  const tasks = result.current.parts([row], []).get('shock')?.tasks
  expect(tasks?.[0]).toMatchObject({ label: 'Service', when: 'ca. 03.–10.05.2027, bei gleichbleibender Nutzung' })
})

it('says when recent use is too little to estimate a task or the swap of a rotation', () => {
  const forecast = {
    asOf: window.from,
    from: window.from,
    throughExclusive: window.from,
    active: true,
    eligibleDays: 40,
    uses: 2,
    missingDays: 0,
    missingUses: 3,
    estimated: false,
  }
  const chain = { kind: 'part', id: 'chain' } as const
  const row = {
    target: chain,
    name: 'Kette',
    typeKey: 'bike.chain',
    review: 'none',
    today: state,
    at: state,
    totals: {},
    lifetime: {},
    care: {
      definitions: [{ id: 'clean', name: 'Reinigen', start: window.from, zone: 'Europe/Berlin', target: chain }],
      tasks: [
        {
          id: 'clean',
          target: chain,
          oneOff: false,
          since: window.from,
          state: 'current',
          primary: 0,
          conditions: [
            {
              metric: 'distance_m',
              limit: 300000,
              state: 'current',
              value: 0,
              minimum: 0,
              remaining: 300000,
              certainty: 'exact',
              historyGap: false,
              missingReadings: 0,
              complete: true,
              source: 'recorded',
            },
          ],
        },
      ],
      forecasts: [{ ...forecast, taskId: 'clean' }],
      measurements: null,
      series: null,
    },
  } satisfies WorkshopRow
  const progress = {
    metric: 'distance_m',
    limit: 400000,
    minimum: 0,
    fraction: 0,
    complete: true,
    due: false,
    remaining: 400000,
    unclear: false,
  } as const
  const rotation = {
    id: 'chains',
    gearId: 'bike',
    position: 'chain',
    memberIds: ['chain'],
    activePartId: 'chain',
    canEnrollOccupant: false,
    nextAction: 'mount',
    paused: false,
    rows: [
      {
        partId: 'chain',
        state: 'mountedHere',
        availability: state,
        lifetime: {},
        candidate: { selectable: false },
        progress: { ...progress, forecast: { ...forecast, taskId: 'rotation:chains' } },
      },
    ],
  } as const
  const hint = 'Noch zu wenig Einsätze für eine Schätzung'
  const { result } = renderHook(() => useCareSummary('Europe/Berlin'))
  const tasks = result.current.parts([row], [rotation]).get('chain')?.tasks
  expect(tasks?.map(task => [task.kind, task.when])).toEqual([
    ['maintenance', hint],
    ['rotation', hint],
  ])

  // With enough use the window replaces the hint; without a forecast there is neither.
  const estimated = { ...forecast, missingUses: 0, estimated: true, dueAt: window.from, dueWindow: window }
  const withWindow = {
    ...rotation,
    rows: [{ ...rotation.rows[0], progress: { ...progress, forecast: { ...estimated, taskId: 'rotation:chains' } } }],
  }
  const withoutForecast = { ...rotation, rows: [{ ...rotation.rows[0], progress }] }
  const plain = { ...row, care: { ...row.care, forecasts: [] } }
  expect(
    result.current
      .parts([plain], [withWindow])
      .get('chain')
      ?.tasks.map(task => task.when),
  ).toEqual([undefined, 'ca. 03.–10.05.2027, bei gleichbleibender Nutzung'])
  expect(
    result.current
      .parts([plain], [withoutForecast])
      .get('chain')
      ?.tasks.map(task => task.when),
  ).toEqual([undefined, undefined])
})

it('calls nothing due on a part of retired equipment, but keeps its plan', () => {
  const chain = { kind: 'part', id: 'chain' } as const
  const row = {
    target: chain,
    name: 'Kette',
    typeKey: 'bike.chain',
    review: 'none',
    today: { ...state, gearState: 'retired' },
    at: state,
    totals: {},
    lifetime: {},
    care: {
      definitions: [{ id: 'clean', name: 'Reinigen', start: window.from, zone: 'UTC', target: chain }],
      tasks: [{ id: 'clean', target: chain, oneOff: false, since: window.from, state: 'overdue', primary: 0 }],
      forecasts: [],
      measurements: [{ id: 'wear', target: chain, unit: 'mm', direction: 'decreasing', warning: true }],
      series: [],
    },
  } as unknown as WorkshopRow
  const { result } = renderHook(() => useCareSummary())
  const states = (reminders: boolean) =>
    result.current.maintenanceOf({ ...row, today: { ...row.today, reminders } }).tasks.map(task => task.state)
  expect(states(true)).toEqual(['overdue', 'measurement'])
  expect(states(false)).toEqual(['upcoming'])
  const [task] = result.current.maintenanceOf({ ...row, today: { ...row.today, reminders: false } }).tasks
  expect(task).toMatchObject({ label: 'Reinigen', detail: 'Ausgemustert' })
})
