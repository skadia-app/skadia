import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { resetAuthSession } from '../authSession'
import { ToastProvider, useToast } from '../toast'
import { AccountSportColorsProvider, GlobalSportSettingsProvider, useGlobalSportSettings } from '../globalSportSettings'
import { groupColorPatch } from '../sportColors'
import { sportColor } from '../sportTaxonomy'

vi.mock('@/api/client', () => ({ apiClient: vi.fn() }))
const api = vi.mocked(apiClient)

function deferredWrite() {
  let resolve!: (value: unknown) => void
  let reject!: (reason: Error) => void
  const promise = new Promise((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

function openAccount(userId = 'one') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ToastProvider>
        <GlobalSportSettingsProvider>
          <AccountSportColorsProvider userId={userId}>{children}</AccountSportColorsProvider>
        </GlobalSportSettingsProvider>
      </ToastProvider>
    </QueryClientProvider>
  )
  return renderHook(() => ({ ...useGlobalSportSettings(), ...useToast() }), {
    wrapper,
  })
}

afterEach(() => {
  cleanup()
  onlineManager.setOnline(true)
  api.mockReset()
  localStorage.clear()
  resetAuthSession()
})

describe('account sport colors', () => {
  it('uses the account for sport colors, including aliases, and ignores unowned browser colors', async () => {
    localStorage.setItem('skadia-sport-colors-global', JSON.stringify({ running: '#123456' }))
    api.mockResolvedValueOnce({ cycling: '#ABCDEF' })
    const { result } = openAccount()
    await waitFor(() => expect(result.current.getSportColor({ sport_type: 'cycling' })).toBe('#ABCDEF'))
    expect(result.current.getSportColor({ sport_type: 'mountain_biking' }, '#112233')).toBe('#ABCDEF')
    expect(result.current.getSportColor({ sport_type: 'running' })).toBe(sportColor('running'))
    expect(result.current.getSportColor({ sport_type: 'running' }, '#112233')).toBe(sportColor('running'))
    expect(api).toHaveBeenCalledTimes(1)
  })

  it('saves a durable category and clears only the targeted sport exceptions atomically', async () => {
    const original = { running: '#111111', walking: '#222222' }
    const saved = { 'category:run': '#AABBCC', walking: original.walking }
    api.mockResolvedValueOnce(original).mockResolvedValueOnce(saved)
    const { result } = openAccount()
    await waitFor(() => expect(result.current.customColors).toEqual(original))
    act(() => result.current.saveColors(groupColorPatch(['running'], '#AABBCC', 'run')))
    await waitFor(() => expect(api).toHaveBeenCalledTimes(2))
    expect(api.mock.calls[1][1]?.body).toEqual({ colors: { 'category:run': '#AABBCC', running: null } })
    await waitFor(() => expect(result.current.customColors).toEqual(saved))
    expect(result.current.getSportColor({ sport_type: 'running' })).toBe('#AABBCC')
    expect(result.current.getSportColor({ sport_type: 'walking' })).toBe(original.walking)
    expect(result.current.getSportColor({ sport_type: 'hiking' })).toBe('#AABBCC')
  })

  it('restores inheritance on a sport reset and preserves exceptions on a category reset', async () => {
    const group = { 'category:run': '#112233' }
    const exception = { hiking: '#ABCDEF' }
    api
      .mockResolvedValueOnce({ ...group, ...exception, running: '#222222' })
      .mockResolvedValueOnce({ ...group, ...exception })
      .mockResolvedValueOnce(exception)
    const { result } = openAccount()
    await waitFor(() => expect(result.current.getSportColor({ sport_type: 'running' })).toBe('#222222'))
    act(() => result.current.saveColors({ running: null }))
    await waitFor(() => expect(result.current.getSportColor({ sport_type: 'running' })).toBe(group['category:run']))
    act(() => result.current.saveColors({ 'category:run': null }))
    await waitFor(() => expect(result.current.getSportColor({ sport_type: 'running' })).toBe(sportColor('running')))
    expect(result.current.getSportColor({ sport_type: 'hiking' })).toBe(exception.hiking)
    expect(api.mock.calls[2][1]?.body).toEqual({ colors: { 'category:run': null } })
  })

  it('saves a group in one patch, then removes a single sport and resets the account', async () => {
    const group = { hiking: '#ABCDEF', walking: '#ABCDEF' }
    api
      .mockResolvedValueOnce({})
      .mockResolvedValueOnce(group)
      .mockResolvedValueOnce({ walking: group.walking })
      .mockResolvedValueOnce({})
    const { result } = openAccount()
    act(() => result.current.saveColors(group))
    await waitFor(() => expect(result.current.customColors).toEqual(group))
    act(() => result.current.saveColors({ hiking: null }))
    await waitFor(() => expect(result.current.customColors).toEqual({ walking: group.walking }))
    act(() => result.current.resetAllColors())
    await waitFor(() => expect(api).toHaveBeenCalledTimes(4))
    expect(api.mock.calls.slice(1).map(([path, options]) => [path, options?.method, options?.body])).toEqual([
      ['/settings/sport-colors', 'PATCH', { colors: group }],
      ['/settings/sport-colors', 'PATCH', { colors: { hiking: null } }],
      ['/settings/sport-colors', 'PATCH', { colors: {}, reset: true }],
    ])
    await waitFor(() => expect(result.current.customColors).toEqual({}))
    expect(localStorage.getItem('skadia-sport-colors-global')).toBeNull()
  })

  it('rolls back failed writes without discarding the next choice', async () => {
    const first = deferredWrite()
    api
      .mockResolvedValueOnce({})
      .mockReturnValueOnce(first.promise)
      .mockImplementation(async (_, options) => (options?.method === 'PATCH' ? { cycling: '#AABBCC' } : {}))
    const { result } = openAccount()
    act(() => {
      result.current.saveColors({ running: '#ABCDEF' })
      result.current.saveColors({ cycling: '#AABBCC' })
    })
    await waitFor(() => expect(result.current.customColors).toEqual({ running: '#ABCDEF', cycling: '#AABBCC' }))
    expect(api).toHaveBeenCalledTimes(2)
    await act(async () => first.reject(new Error('offline')))
    await waitFor(() => expect(result.current.toasts).toHaveLength(1))
    await waitFor(() => expect(result.current.customColors).toEqual({ cycling: '#AABBCC' }))
  })

  it('reports an offline save instead of keeping a temporary choice until reconnect', async () => {
    api.mockResolvedValueOnce({ hiking: '#123456' }).mockRejectedValueOnce(new TypeError('offline'))
    const { result } = openAccount()
    await waitFor(() => expect(result.current.getSportColor({ sport_type: 'hiking' })).toBe('#123456'))
    onlineManager.setOnline(false)
    act(() => result.current.saveColors({ hiking: '#abcdef' }))
    await waitFor(() => expect(result.current.toasts).toHaveLength(1))
    expect(result.current.getSportColor({ sport_type: 'hiking' })).toBe('#123456')
    expect(api.mock.calls[1][1]?.method).toBe('PATCH')
  })

  it('does not send a queued write with a later login', async () => {
    const first = deferredWrite()
    api.mockResolvedValueOnce({}).mockReturnValueOnce(first.promise).mockResolvedValueOnce({ hiking: '#555555' })
    const account = openAccount()
    act(() => {
      account.result.current.saveColors({ running: '#ABCDEF' })
      account.result.current.resetAllColors()
    })
    await waitFor(() => expect(api).toHaveBeenCalledTimes(2))
    account.unmount()
    resetAuthSession()
    const next = openAccount('two')
    await act(async () => first.resolve({ running: '#ABCDEF' }))
    await waitFor(() => expect(next.result.current.customColors).toEqual({ hiking: '#555555' }))
    expect(api.mock.calls.filter(([, options]) => options?.method === 'PATCH')).toHaveLength(1)
  })
})
