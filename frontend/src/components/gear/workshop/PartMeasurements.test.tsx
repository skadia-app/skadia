import { render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { ServicePoint, ServiceSeries, WorkshopRow } from '@/api/workshop'
import { beyondLimit, PartMeasurements } from './PartMeasurements'

const records = vi.hoisted(() => vi.fn())
vi.mock('./useRecords', () => ({ useRecords: records }))

const target = { kind: 'part', id: 'tire' }
const tread: ServiceSeries = {
  id: 'tread',
  operationId: 'op-series',
  target,
  key: 'tread',
  name: 'Tread depth',
  unit: 'mm',
  direction: 'decreasing',
  limit: 1.5,
}
const point = (id: string, at: string, value: number): ServicePoint => ({
  id,
  seriesId: 'tread',
  at,
  order: 1,
  value,
  operationId: 'op-' + id,
  target,
})

function row(warning: boolean): WorkshopRow {
  const where = { state: 'mounted', free: false, active: true, reminders: true } as const
  return {
    target,
    name: 'Front tire',
    typeKey: 'bike.tire',
    review: 'none',
    today: where,
    at: where,
    totals: {},
    lifetime: {},
    care: { series: [tread], measurements: [{ ...tread, warning }] },
  } as unknown as WorkshopRow
}

function show(points: ServicePoint[], warning = false) {
  records.mockReturnValue({ view: { points }, pending: false, failed: false, more: false })
  return render(<PartMeasurements row={row(warning)} zone="UTC" />)
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

it('flags the series and every reading past the wear limit as the maintenance plan does', () => {
  show([point('a', '2026-03-01T10:00:00Z', 2.4), point('b', '2026-04-01T10:00:00Z', 1.2)], true)
  expect(screen.getByText('Wear limit reached')).toBeInTheDocument()
  expect(screen.getByText('Warning at 1.5 mm or below')).toBeInTheDocument()
  const readings = screen.getAllByRole('listitem')
  expect(within(readings[0]).getByText('1.2 mm · wear limit reached')).toBeInTheDocument()
  expect(within(readings[1]).getByText('2.4 mm')).toBeInTheDocument()
  const dots = screen.getByRole('img', { name: /tread depth/i }).querySelectorAll('circle')
  expect([...dots].map(dot => dot.getAttribute('class'))).toEqual(['fill-current', 'fill-rose-600 dark:fill-rose-400'])
})

it('shows a single reading as a dot on the chart', () => {
  show([point('a', '2026-03-01T10:00:00Z', 2.4)])
  const chart = screen.getByRole('img', { name: /tread depth/i })
  expect(chart.querySelectorAll('circle')).toHaveLength(1)
  expect(chart.querySelector('polyline')).toBeNull()
  expect(screen.queryByText('Wear limit reached')).toBeNull()
})

it('compares readings with the limit in the direction of wear', () => {
  expect(beyondLimit(tread, 1.5)).toBe(true)
  expect(beyondLimit(tread, 1.6)).toBe(false)
  expect(beyondLimit({ direction: 'increasing', limit: 80 }, 81)).toBe(true)
  expect(beyondLimit({ direction: 'increasing' }, 81)).toBe(false)
})
