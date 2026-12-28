import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useMouseCoordinatesPreference } from './useMouseCoordinatesPreference'

vi.mock('@/providers/UserProvider', () => ({ ANONYMOUS_USER_ID: 'anon', useCurrentUserId: vi.fn() }))

afterEach(() => {
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('useMouseCoordinatesPreference', () => {
  it('restores only the current account’s choice', () => {
    vi.mocked(useCurrentUserId).mockReturnValue('first')
    const view = renderHook(useMouseCoordinatesPreference)
    expect(view.result.current.enabled).toBe(false)
    act(() => view.result.current.setEnabled(true))
    expect(view.result.current.enabled).toBe(true)

    vi.mocked(useCurrentUserId).mockReturnValue('second')
    view.rerender()
    expect(view.result.current.enabled).toBe(false)
    act(() => view.result.current.setEnabled(false))

    vi.mocked(useCurrentUserId).mockReturnValue('first')
    view.rerender()
    expect(view.result.current.enabled).toBe(true)
    view.unmount()
    expect(renderHook(useMouseCoordinatesPreference).result.current.enabled).toBe(true)
    expect(localStorage.length).toBe(2)
  })

  it('keeps an unknown profile’s choice in the view only', () => {
    vi.mocked(useCurrentUserId).mockReturnValue('anon')
    const view = renderHook(useMouseCoordinatesPreference)
    act(() => view.result.current.setEnabled(true))
    expect(view.result.current.enabled).toBe(true)
    expect(localStorage.length).toBe(0)
    view.unmount()
    expect(renderHook(useMouseCoordinatesPreference).result.current.enabled).toBe(false)
  })

  it('keeps working in the current view when browser storage is blocked', () => {
    vi.mocked(useCurrentUserId).mockReturnValue('first')
    const blocked = () => {
      throw new DOMException('Storage blocked', 'SecurityError')
    }
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(blocked)
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(blocked)
    const view = renderHook(useMouseCoordinatesPreference)
    act(() => view.result.current.setEnabled(true))
    expect(view.result.current.enabled).toBe(true)
    view.unmount()
    expect(renderHook(useMouseCoordinatesPreference).result.current.enabled).toBe(false)
  })
})
