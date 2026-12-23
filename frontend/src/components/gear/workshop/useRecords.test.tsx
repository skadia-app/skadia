import { renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { useRecords } from './useRecords'

const { pages } = vi.hoisted(() => ({ pages: vi.fn() }))
vi.mock('@/api/workshop', () => ({ useWorkshopPages: pages }))

it('keeps what each page says about its own operations', () => {
  const page = (id: string) => ({
    revision: '1',
    section: 'operations',
    operations: [{ id }],
    activityTitles: { [`ride-${id}`]: id },
    exchanges: { [id]: [{ mountedPartId: id }] },
    batches: { [id]: 'batch' },
  })
  pages.mockReturnValue({ data: { pages: [page('a'), page('b')] } })
  const { view } = renderHook(() => useRecords({ section: 'operations' })).result.current
  expect(view?.operations).toHaveLength(2)
  expect(view?.activityTitles).toEqual({ 'ride-a': 'a', 'ride-b': 'b' })
  expect(Object.keys(view?.exchanges ?? {})).toEqual(['a', 'b'])
  expect(view?.batches).toEqual({ a: 'batch', b: 'batch' })
})
