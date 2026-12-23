import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { resetAuthSession } from '@/lib/authSession'
import { fetchWorkshop, useWorkshopPages } from './workshop'

const { apiClient, owner } = vi.hoisted(() => ({ apiClient: vi.fn(), owner: vi.fn(() => 'owner') }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: owner }))

function setup() {
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  return { client, wrapper }
}

afterEach(() => {
  owner.mockReturnValue('owner')
  apiClient.mockReset()
})

describe('Workshop API', () => {
  it('sends the kind filter and the operation order and reads photo and gear names from the view', async () => {
    apiClient.mockResolvedValueOnce({
      items: [{ target: { kind: 'part', id: 'tyre' }, photoDocumentId: 'photo-1' }],
      notices: { rows: [{ id: 'n1', gearId: 'bike', gearName: 'Gravel' }] },
    })
    const view = await fetchWorkshop({ view: 'inventory', kind: 'part', section: 'items' })
    expect(apiClient).toHaveBeenLastCalledWith('/gear/workshop?view=inventory&kind=part&section=items', {
      signal: undefined,
    })
    expect(view.items[0].photoDocumentId).toBe('photo-1')
    expect(view.notices?.rows?.[0].gearName).toBe('Gravel')

    apiClient.mockResolvedValueOnce({ operations: [] })
    await fetchWorkshop({ view: 'inventory', section: 'operations', order: 'desc', limit: 5 })
    expect(apiClient).toHaveBeenLastCalledWith('/gear/workshop?view=inventory&section=operations&order=desc&limit=5', {
      signal: undefined,
    })
  })

  it('requests the next page with the same selection and never reuses pages across sessions', async () => {
    const { wrapper } = setup()
    const params = { gear: 'bicycle', section: 'evidence', from: '2026-01-01', through: '2026-01-31' } as const
    apiClient.mockResolvedValueOnce({ revision: '2', nextCursor: 'opaque+1' }).mockResolvedValueOnce({ revision: '2' })
    const { result } = renderHook(() => useWorkshopPages(params), { wrapper })
    await waitFor(() => expect(result.current.hasNextPage).toBe(true))
    await act(async () => {
      await result.current.fetchNextPage()
    })
    expect(apiClient).toHaveBeenLastCalledWith(
      '/gear/workshop?gear=bicycle&section=evidence&from=2026-01-01&through=2026-01-31&cursor=opaque%2B1',
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    )
    await waitFor(() => expect(result.current.data?.pages).toHaveLength(2))

    apiClient.mockImplementation(() => new Promise(() => {}))
    act(() => {
      owner.mockReturnValue('second-owner')
      resetAuthSession()
    })
    await waitFor(() => expect(result.current.data).toBeUndefined())
    expect(apiClient).toHaveBeenLastCalledWith(
      '/gear/workshop?gear=bicycle&section=evidence&from=2026-01-01&through=2026-01-31',
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    )
  })

  it('starts a list over when the workshop changed before its next page', async () => {
    const { wrapper } = setup()
    const changed = { error: 'workshop_changed', message: 'changed' }
    apiClient
      .mockResolvedValueOnce({ revision: '2', nextCursor: 'old', items: [] })
      .mockRejectedValueOnce(new ApiError(409, JSON.stringify(changed), changed))
      .mockResolvedValueOnce({ revision: '3', nextCursor: 'new', items: [] })
    const { result } = renderHook(() => useWorkshopPages({ view: 'inventory' }), { wrapper })
    await waitFor(() => expect(result.current.hasNextPage).toBe(true))
    await act(async () => {
      await result.current.fetchNextPage()
    })
    await waitFor(() => expect(result.current.data?.pages.map(page => page.revision)).toEqual(['3']))
    expect(result.current.isError).toBe(false)
    expect(apiClient).toHaveBeenCalledTimes(3)
  })
})
