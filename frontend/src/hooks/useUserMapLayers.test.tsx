import React from 'react'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useUserMapLayers, useUserMapLayersMutations } from './useUserMapLayers'
import { fetchUserMapLayers, patchUserMapLayer } from '@/api/mapLayers'

// All mock implementations must live inside vi.mock factory (hoisting constraint).
vi.mock('@/api/mapLayers', () => {
  return {
    fetchUserMapLayers: vi.fn().mockResolvedValue([
      {
        id: 1,
        name: 'Mein Layer',
        url_template: 'https://t.example.org/{z}/{x}/{y}.png',
        default_opacity: 80,
        enabled: true,
        sort_order: 0,
        created_at: '',
        updated_at: '',
      },
    ]),
    createUserMapLayer: vi.fn().mockResolvedValue({
      id: 2,
      name: 'Neu',
      url_template: 'x',
      default_opacity: 100,
      enabled: true,
      sort_order: 1,
      created_at: '',
      updated_at: '',
    }),
    patchUserMapLayer: vi.fn().mockResolvedValue(undefined),
    deleteUserMapLayer: vi.fn().mockResolvedValue(undefined),
    bulkSortUserMapLayers: vi.fn().mockResolvedValue(undefined),
  }
})

const userId = vi.hoisted(() => ({ current: 'user-1' }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => userId.current,
}))

const makeWrapper = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const Wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  )
  return { qc, Wrapper }
}

beforeEach(() => {
  vi.clearAllMocks()
  userId.current = 'user-1'
})

describe('useUserMapLayers', () => {
  it('fetches user map layers and exposes them', async () => {
    const { Wrapper } = makeWrapper()
    const { result } = renderHook(() => useUserMapLayers(), { wrapper: Wrapper })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(result.current.data).toHaveLength(1)
    expect(result.current.data![0].name).toBe('Mein Layer')
  })

  it('sends no request while no user is known', async () => {
    userId.current = 'anon'
    const { Wrapper } = makeWrapper()
    const { result } = renderHook(() => useUserMapLayers(), { wrapper: Wrapper })
    await act(async () => {})
    expect(fetchUserMapLayers).not.toHaveBeenCalled()
    expect(result.current.isLoading).toBe(false)
  })
})

describe('useUserMapLayersMutations', () => {
  it('invalidates user-map-layers after create', async () => {
    const { Wrapper, qc } = makeWrapper()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    const { result } = renderHook(() => useUserMapLayersMutations(), { wrapper: Wrapper })
    await act(async () => {
      await result.current.create.mutateAsync({ name: 'Neu' })
    })
    expect(spy).toHaveBeenCalledWith({ queryKey: ['user-map-layers', 'user-1'] })
  })

  it('invalidates user-map-layers after remove', async () => {
    const { Wrapper, qc } = makeWrapper()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    const { result } = renderHook(() => useUserMapLayersMutations(), { wrapper: Wrapper })
    await act(async () => {
      await result.current.remove.mutateAsync(1)
    })
    expect(spy).toHaveBeenCalledWith({ queryKey: ['user-map-layers', 'user-1'] })
  })

  it('invalidates user-map-layers after update', async () => {
    const { Wrapper, qc } = makeWrapper()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    const { result } = renderHook(() => useUserMapLayersMutations(), { wrapper: Wrapper })
    await act(async () => {
      await result.current.update.mutateAsync({ id: 1, body: { name: 'Geändert' } })
    })
    expect(spy).toHaveBeenCalledWith({ queryKey: ['user-map-layers', 'user-1'] })
  })

  it('invalidates user-map-layers after sort', async () => {
    const { Wrapper, qc } = makeWrapper()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    const { result } = renderHook(() => useUserMapLayersMutations(), { wrapper: Wrapper })
    await act(async () => {
      await result.current.sort.mutateAsync([{ id: 1, sort_order: 0 }])
    })
    expect(spy).toHaveBeenCalledWith({ queryKey: ['user-map-layers', 'user-1'] })
  })

  describe('changes from the layer list', () => {
    const KEY = ['user-map-layers', 'user-1']
    const setup = () => {
      const { Wrapper, qc } = makeWrapper()
      qc.setQueryData(KEY, [
        { id: 1, default_opacity: 80, enabled: true },
        { id: 2, default_opacity: 80, enabled: true },
      ])
      const { result } = renderHook(() => useUserMapLayersMutations(), { wrapper: Wrapper })
      const opacities = () => qc.getQueryData<{ default_opacity: number }[]>(KEY)!.map(l => l.default_opacity)
      return { result, opacities }
    }

    it('previews a change without a request', async () => {
      const { result, opacities } = setup()
      await act(async () => {
        result.current.preview(1, { default_opacity: 55 })
        result.current.preview(1, { default_opacity: 60 })
      })
      expect(opacities()).toEqual([60, 80])
      expect(patchUserMapLayer).not.toHaveBeenCalled()
    })

    it('shows a change at once and saves it with one request', async () => {
      const { result, opacities } = setup()
      act(() => result.current.updateOptimistic(1, { default_opacity: 60 }))
      expect(opacities()).toEqual([60, 80])
      await waitFor(() => expect(patchUserMapLayer).toHaveBeenCalledTimes(1))
      expect(patchUserMapLayer).toHaveBeenCalledWith(1, { default_opacity: 60 })
    })

    it('takes a change back that could not be saved', async () => {
      vi.mocked(patchUserMapLayer).mockRejectedValueOnce(new Error('refused'))
      const { result, opacities } = setup()
      act(() => result.current.updateOptimistic(1, { default_opacity: 60 }))
      expect(opacities()).toEqual([60, 80])
      await waitFor(() => expect(opacities()).toEqual([80, 80]))
    })
  })
})
