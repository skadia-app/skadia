import { describe, expect, it, vi } from 'vitest'
import { applyMapStyle } from './applyMapStyle'

const style = { version: 8 as const, sources: {}, layers: [] }

describe('applyMapStyle', () => {
  it('ignores a missing map, style, key, and the style already used by the constructor', () => {
    const map = { setStyle: vi.fn() }
    const appliedKey = { current: 'initial' }
    const cancel = vi.fn()
    applyMapStyle(null, style, 'next', appliedKey, cancel)
    applyMapStyle(map, null, 'next', appliedKey, cancel)
    applyMapStyle(map, '', 'next', appliedKey, cancel)
    applyMapStyle(map, style, null, appliedKey, cancel)
    applyMapStyle(map, style, '', appliedKey, cancel)
    applyMapStyle(map, style, 'initial', appliedKey, cancel)
    expect(appliedKey.current).toBe('initial')
    expect(cancel).not.toHaveBeenCalled()
    expect(map.setStyle).not.toHaveBeenCalled()
  })

  it('records the key before cancellation and replaces only after it, without reentrant replacement', () => {
    const map = { setStyle: vi.fn() }
    const appliedKey = { current: null as string | null }
    const cancel = vi.fn(() => {
      expect(appliedKey.current).toBe('next')
      expect(map.setStyle).not.toHaveBeenCalled()
      applyMapStyle(map, style, 'next', appliedKey, cancel)
    })
    applyMapStyle(map, style, 'next', appliedKey, cancel)
    expect(cancel).toHaveBeenCalledOnce()
    expect(map.setStyle).toHaveBeenCalledExactlyOnceWith(style)
  })

  it('keeps keys per map instance and accepts style URLs', () => {
    const first = { setStyle: vi.fn() }
    const second = { setStyle: vi.fn() }
    const firstKey = { current: null as string | null }
    const secondKey = { current: null as string | null }
    applyMapStyle(first, '/example-style.json', 'same', firstKey)
    applyMapStyle(first, style, 'same', firstKey)
    applyMapStyle(second, style, 'same', secondKey)
    expect(first.setStyle).toHaveBeenCalledExactlyOnceWith('/example-style.json')
    expect(second.setStyle).toHaveBeenCalledExactlyOnceWith(style)
  })
})
