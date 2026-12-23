import { act, renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { useAddressText } from './useAddressText'

it('keeps typed text while the address catches up and follows any other address', () => {
  const write = vi.fn()
  const { result, rerender } = renderHook(({ address }) => useAddressText(address, write), {
    initialProps: { address: 'old' },
  })
  const text = () => result.current[0]
  act(() => result.current[1]('t'))
  act(() => result.current[1]('tr'))
  act(() => result.current[1]('tra'))
  expect(write.mock.calls).toEqual([['t'], ['tr'], ['tra']])
  rerender({ address: 't' })
  expect(text()).toBe('tra')
  // The router may skip addresses that were replaced before it got to them.
  rerender({ address: 'tra' })
  expect(text()).toBe('tra')
  rerender({ address: 'old' })
  expect(text()).toBe('old')
  rerender({ address: 'tr' })
  expect(text()).toBe('tr')
})
