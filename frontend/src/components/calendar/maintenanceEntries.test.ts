import { describe, expect, it } from 'vitest'
import type { Notice } from '@/api/workshop'
import { workshopNoticeHref } from '@/components/gear/workshop/workshopLinks'
import { entriesByDay, groupByEquipment, maintenanceEntries, noticeWindow } from './maintenanceEntries'

const today = '2027-03-10'

function notice(id: string, fields: Partial<Notice>): Notice {
  return { id, kind: 'task', target: { kind: 'part', id: `p-${id}` }, gearId: 'bike', state: 'current', ...fields }
}

describe('maintenanceEntries', () => {
  it('puts due, overdue and wear-limit notices on today', () => {
    const entries = maintenanceEntries(
      [
        notice('a', { state: 'overdue', dueAt: '2027-02-01T00:00:00Z' }),
        notice('b', { state: 'due' }),
        notice('c', { kind: 'measurement', state: 'wearLimit' }),
      ],
      'UTC',
      today,
    )
    expect(entries.map(e => [e.key, e.timing, e.window])).toEqual([
      ['task:a', 'due', { from: today, through: today }],
      ['task:b', 'due', { from: today, through: today }],
      ['measurement:c', 'due', { from: today, through: today }],
    ])
  })

  it('keeps exact deadlines on their day in the workshop zone, also for stored parts', () => {
    // Midnight in Berlin is the evening before in UTC.
    const stored = notice('d', { state: 'dueSoon', dueAt: '2027-04-04T22:00:00Z', gearId: undefined })
    const [entry] = maintenanceEntries([stored], 'Europe/Berlin', today)
    expect(entry.timing).toBe('deadline')
    expect(entry.window).toEqual({ from: '2027-04-05', through: '2027-04-05' })
    expect(entry.href).toBe('/gear?tab=wear&care=tasks&focus=d&careFilter=all')
  })

  it('marks usage estimates as forecasts', () => {
    const [entry] = maintenanceEntries(
      [notice('e', { state: 'current', dueAt: '2027-05-01T00:00:00Z', estimated: true })],
      '',
      today,
    )
    expect(entry.timing).toBe('forecast')
    expect(entry.window).toEqual({ from: '2027-05-01', through: '2027-05-01' })
  })

  it('moves a date that already passed to today and skips notices without a date', () => {
    const entries = maintenanceEntries(
      [
        notice('f', { state: 'dueSoon', dueAt: '2027-03-01T00:00:00Z' }),
        notice('g', { state: 'unclear', dueAt: '2027-04-01T00:00:00Z' }),
        notice('h', { state: 'dueSoon' }),
        notice('i', { kind: 'rotation', state: 'dueSoon' }),
        notice('j', { state: 'completed', dueAt: '2027-04-01T00:00:00Z' }),
      ],
      'UTC',
      today,
    )
    expect(entries.map(e => [e.key, e.timing, e.window.from])).toEqual([['task:f', 'due', today]])
  })

  it('lists each notice once', () => {
    const due = notice('k', { state: 'due' })
    expect(maintenanceEntries([due, due], 'UTC', today)).toHaveLength(1)
  })
})

describe('noticeWindow', () => {
  it('has no window without a valid date', () => {
    expect(noticeWindow(notice('a', {}), 'UTC')).toBeUndefined()
    expect(noticeWindow(notice('a', { dueAt: 'later' }), 'UTC')).toBeUndefined()
  })

  it('reads the estimated range of local days in the workshop zone', () => {
    // Both ends are the first instants of their days in Berlin, the evening before in UTC.
    const estimate = notice('w', {
      estimated: true,
      dueAt: '2027-05-02T22:00:00Z',
      dueWindow: { from: '2027-05-02T22:00:00Z', through: '2027-05-09T22:00:00Z' },
    })
    expect(noticeWindow(estimate, 'Europe/Berlin')).toEqual({ from: '2027-05-03', through: '2027-05-10' })
    const [entry] = maintenanceEntries([estimate], 'Europe/Berlin', today)
    expect(entry).toMatchObject({ timing: 'forecast', window: { from: '2027-05-03', through: '2027-05-10' } })
  })

  it('falls back to the single day when the range is unusable or the date is exact', () => {
    const broken = { from: 'x', through: '2027-05-09T22:00:00Z' }
    expect(
      noticeWindow(notice('b', { estimated: true, dueAt: '2027-05-02T22:00:00Z', dueWindow: broken }), 'Europe/Berlin'),
    ).toEqual({ from: '2027-05-03', through: '2027-05-03' })
    const exact = notice('c', {
      dueAt: '2027-05-02T22:00:00Z',
      dueWindow: { from: '2027-05-02T22:00:00Z', through: '2027-05-09T22:00:00Z' },
    })
    expect(noticeWindow(exact, 'Europe/Berlin')).toEqual({ from: '2027-05-03', through: '2027-05-03' })
  })
})

describe('entriesByDay', () => {
  const entries = maintenanceEntries(
    [
      notice('late', { state: 'current', dueAt: '2027-03-20T00:00:00Z', estimated: true }),
      notice('fixed', { state: 'current', dueAt: '2027-03-20T00:00:00Z' }),
      notice('now', { state: 'overdue' }),
      notice('outside', { state: 'current', dueAt: '2027-06-01T00:00:00Z' }),
    ],
    'UTC',
    today,
  )

  it('groups the visible entries by day, most urgent first', () => {
    const days = entriesByDay(entries, '2027-03-01', '2027-03-31')
    expect([...days.keys()].sort()).toEqual([today, '2027-03-20'])
    expect(days.get('2027-03-20')?.map(e => e.key)).toEqual(['task:fixed', 'task:late'])
  })

  it('draws a window that began earlier on the first visible day', () => {
    const range = [{ ...entries[0], window: { from: '2027-03-18', through: '2027-03-25' } }]
    expect([...entriesByDay(range, '2027-03-22', '2027-04-30').keys()]).toEqual(['2027-03-22'])
    expect(entriesByDay(range, '2027-03-26', '2027-04-30').size).toBe(0)
  })
})

describe('workshopNoticeHref', () => {
  it('opens the notice in the maintenance tab of its equipment', () => {
    expect(workshopNoticeHref({ kind: 'rotation', id: 'r 1', gearId: 'bike/1' })).toBe(
      '/gear/bike%2F1?tab=wear&care=rotation&focus=r+1&careFilter=all',
    )
  })
})

describe('groupByEquipment', () => {
  it('groups by equipment in order of the most urgent entry and keeps stored parts apart', () => {
    const entries = maintenanceEntries(
      [
        notice('a', { state: 'overdue', gearId: 'road' }),
        notice('b', { state: 'due', gearId: undefined }),
        notice('c', { state: 'due', gearId: 'trail' }),
        notice('d', { state: 'wearLimit', kind: 'measurement', gearId: 'road' }),
      ],
      'UTC',
      today,
    ).map(entry => ({ ...entry, equipment: entry.notice.gearId?.toUpperCase() }))
    expect(groupByEquipment(entries).map(g => [g.key, g.equipment, g.entries.map(e => e.notice.id)])).toEqual([
      ['road', 'ROAD', ['a', 'd']],
      ['', undefined, ['b']],
      ['trail', 'TRAIL', ['c']],
    ])
  })
})
