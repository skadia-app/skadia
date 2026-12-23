import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopQuery, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { InventoryAt } from './InventoryAt'

const { records } = vi.hoisted(() => ({ records: vi.fn() }))
vi.mock('./useRecords', () => ({ useRecords: records }))

const at = { state: 'active', free: false, active: true, reminders: true } as const
const row = (name: string, more: Partial<WorkshopRow> = {}): WorkshopRow => ({
  target: { kind: 'part', id: 'chain' },
  name,
  typeKey: 'bike.chain',
  review: 'none',
  at,
  today: at,
  totals: {},
  lifetime: {},
  ...more,
})
const definition = { typeKey: 'bike.chain', target: { kind: 'part', id: 'chain' } }
const today = [row('today', { identity: { name: 'today', typeKey: 'bike.chain', definition } })]

/** What the server has answered so far, by the time asked for. */
const answers = new Map<string, WorkshopRow[] | 'failed'>()
const retry = vi.fn()

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.useFakeTimers()
  answers.clear()
  records.mockReset()
  records.mockImplementation((query: WorkshopQuery) => {
    const answer = query.asOf ? answers.get(query.asOf) : today
    const items = answer === 'failed' ? undefined : answer
    return { view: items && { revision: '1', items }, pending: !answer, failed: answer === 'failed', retry }
  })
})
afterEach(() => vi.useRealTimers())

const view = (time: string | undefined) => (
  <InventoryAt today={today} at={time}>
    {({ parts, pending, failed }) => (
      <>
        <input aria-label="entry" />
        <p data-testid="rows">{parts.map(part => part.name).join()}</p>
        <p data-testid="state">{pending ? 'pending' : failed ? 'failed' : 'ready'}</p>
      </>
    )}
  </InventoryAt>
)
const shown = () => [screen.getByTestId('rows').textContent, screen.getByTestId('state').textContent]
const settle = () => act(() => vi.advanceTimersByTime(300))

it('keeps the editor and its rows while the state of another time is read', () => {
  const { rerender } = render(view(undefined))
  expect(shown()).toEqual(['today', 'ready'])
  fireEvent.change(screen.getByLabelText('entry'), { target: { value: 'typed' } })
  rerender(view('2026-01-01T00:00:00Z'))
  expect(shown()).toEqual(['today', 'pending'])
  settle()
  expect(shown()).toEqual(['today', 'pending'])
  answers.set('2026-01-01T00:00:00Z', [row('january')])
  rerender(view('2026-01-01T00:00:00Z'))
  expect(shown()).toEqual(['january', 'ready'])
  // A time that is being typed changes nothing yet.
  rerender(view(''))
  expect(shown()).toEqual(['january', 'ready'])
  answers.set('2026-02-01T00:00:00Z', 'failed')
  rerender(view('2026-02-01T00:00:00Z'))
  settle()
  expect(shown()).toEqual(['january', 'failed'])
  rerender(view(undefined))
  expect(shown()).toEqual(['today', 'ready'])
  expect(screen.getByLabelText('entry')).toHaveValue('typed')
})

it('asks once for a time that is typed quickly', () => {
  const { rerender } = render(view(undefined))
  for (const day of ['01', '02', '03']) rerender(view(`2026-01-${day}T00:00:00Z`))
  settle()
  const asked = new Set(records.mock.calls.map(([query]) => query.asOf))
  expect([...asked]).toEqual([undefined, '2026-01-03T00:00:00Z'])
})

it('waits for the rows before an editor opens in the past', () => {
  const time = '2026-01-01T00:00:00Z'
  const { rerender } = render(view(time))
  expect(screen.queryByTestId('rows')).toBeNull()
  expect(screen.getByRole('status')).toBeInTheDocument()
  answers.set(time, 'failed')
  rerender(view(time))
  fireEvent.click(screen.getByRole('button'))
  expect(retry).toHaveBeenCalledOnce()
  answers.set(time, [row('january')])
  rerender(view(time))
  expect(shown()).toEqual(['january', 'ready'])
})

it('uses the details of today for a part that is recorded only later', () => {
  const time = '2026-01-01T00:00:00Z'
  answers.set(time, [row('january')])
  const seen = vi.fn(() => null)
  render(
    <InventoryAt today={today} at={time}>
      {seen}
    </InventoryAt>,
  )
  expect(seen).toHaveBeenLastCalledWith(
    expect.objectContaining({ parts: [expect.objectContaining({ name: 'january', identity: today[0].identity })] }),
  )
})
