import { renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopRow, Notice, NoticePage } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { noticeCounts } from '@/test/noticeCounts'
import { useWorkshopNotice } from './useWorkshopNotice'

vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const where = { state: 'active', free: false, active: true, reminders: true } as const
const tyre = { kind: 'part', id: 'tyre' }

function gear(notices?: NoticePage): WorkshopRow {
  return {
    target: { kind: 'gear', id: 'bike' },
    name: 'Trail bike',
    typeKey: 'bike',
    review: 'none',
    today: where,
    at: where,
    totals: {},
    lifetime: {},
    notices,
  }
}

const inspection: Notice = {
  id: 'inspect',
  kind: 'task',
  name: 'Inspect front tyre',
  target: tyre,
  targetName: 'Front tyre #42',
  state: 'overdue',
  task: {
    id: 'inspect',
    target: tyre,
    oneOff: false,
    since: '2026-01-01T00:00:00Z',
    state: 'overdue',
    primary: 0,
    conditions: [
      {
        metric: 'moving_time_s',
        limit: 108000,
        state: 'overdue',
        value: 122400,
        minimum: 122400,
        remaining: -14400,
        certainty: 'exact',
        historyGap: false,
        missingReadings: 0,
        complete: true,
        source: 'activities',
      },
    ],
  },
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('useWorkshopNotice', () => {
  it('shows the first notice chosen by the server with the counts of the plan and both links', () => {
    const links = { openNotice: vi.fn(), openAll: vi.fn() }
    // Case 23: one tyre with three notices plus a task directly on the bike gives four notices.
    const page = {
      counts: noticeCounts({ open: 4, tasks: 3, measurements: 1, parts: 1, all: 6, due: 3, dueSoon: 1, unclear: 2 }),
      first: inspection,
      matches: 4,
      rows: null,
    }
    const { result } = renderHook(() => useWorkshopNotice(gear(page), links))
    const notice = result.current
    expect(notice?.label).toBe('Front tyre #42 · Inspect front tyre · 4 hr over the limit')
    expect(notice).toMatchObject({
      tone: 'due',
      count: 6,
      summary: '3 due now · 1 due soon · 2 to clarify',
    })
    notice?.onOpen?.()
    expect(links.openNotice).toHaveBeenCalledWith({ ...inspection, gearId: 'bike' })
    notice?.onShowAll?.()
    expect(links.openAll).toHaveBeenCalledWith('bike', 'all')
  })

  it('marks a reached wear limit as due', () => {
    const measurement: Notice = {
      id: 'depth',
      kind: 'measurement',
      name: 'Tread depth',
      target: tyre,
      state: 'wearLimit',
    }
    const page = {
      counts: noticeCounts({ open: 1, measurements: 1, due: 1, all: 1 }),
      first: measurement,
      matches: 1,
      rows: null,
    }
    const { result } = renderHook(() => useWorkshopNotice(gear(page), { openNotice: vi.fn(), openAll: vi.fn() }))
    expect(result.current?.tone).toBe('due')
  })

  it('keeps open questions in sight while nothing is due', () => {
    const links = { openNotice: vi.fn(), openAll: vi.fn() }
    const page = {
      counts: noticeCounts({ unclear: 2, all: 2 }),
      first: { ...inspection, state: 'unclear' as const },
      matches: 2,
      rows: null,
    }
    const { result } = renderHook(() => useWorkshopNotice(gear(page), links))
    expect(result.current).toMatchObject({ label: 'Nothing due', summary: '2 to clarify' })
    result.current?.onShowAll?.()
    expect(links.openAll).toHaveBeenCalledWith('bike', 'all')
  })

  it('does not pass planned work off as due today', () => {
    const links = { openNotice: vi.fn(), openAll: vi.fn() }
    const planned = { ...inspection, state: 'current' as const, task: undefined }
    const page = { counts: noticeCounts({ all: 1, current: 1 }), first: planned, matches: 1, rows: null }
    const { result } = renderHook(() => useWorkshopNotice(gear(page), links))
    expect(result.current?.label).toMatch(/^Nothing due · Up next: Front tyre #42/)
    expect(result.current?.tone).toBeUndefined()
    result.current?.onOpen?.()
    expect(links.openNotice).toHaveBeenCalled()
  })

  it('says so when nothing is open and stays empty without a notice summary', () => {
    const links = { openNotice: vi.fn(), openAll: vi.fn() }
    const { result, rerender } = renderHook(({ row }) => useWorkshopNotice(row, links), {
      initialProps: { row: gear({ counts: noticeCounts(), matches: 0, rows: null }) },
    })
    expect(result.current).toMatchObject({ label: 'Nothing due', summary: undefined })
    rerender({ row: gear() })
    expect(result.current).toBeUndefined()
  })
})
