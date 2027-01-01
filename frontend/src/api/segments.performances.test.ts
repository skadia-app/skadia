import { expect, it, vi } from 'vitest'
import { fetchSegmentPerformances } from './segments'

const { client } = vi.hoisted(() => ({ client: vi.fn() }))
vi.mock('./client', () => ({ apiClient: client }))

it('asks for own times of all time or of a period', async () => {
  await fetchSegmentPerformances('seg')
  expect(client).toHaveBeenLastCalledWith('/segments/seg/performances', { signal: undefined })
  const { signal } = new AbortController()
  await fetchSegmentPerformances('seg', { from: '2026-01-01', to: undefined }, signal)
  expect(client).toHaveBeenLastCalledWith('/segments/seg/performances?from=2026-01-01', { signal })
})
