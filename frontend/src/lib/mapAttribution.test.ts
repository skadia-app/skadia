import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { keepControlsAboveAttribution } from '@/lib/mapAttribution'

describe('keepControlsAboveAttribution', () => {
  let resized: () => void
  let ended: ReturnType<typeof vi.fn>
  let holder: HTMLElement
  let map: HTMLElement
  let attribution: HTMLElement
  const bottom = () => holder.style.getPropertyValue('--map-controls-bottom')

  beforeEach(() => {
    ended = vi.fn()
    vi.stubGlobal(
      'ResizeObserver',
      class {
        disconnect = ended
        observe = vi.fn()
        constructor(callback: () => void) {
          resized = callback
        }
      },
    )
    holder = document.createElement('div')
    holder.innerHTML = '<div><details class="maplibregl-ctrl-attrib"></details></div>'
    map = holder.firstElementChild as HTMLElement
    attribution = map.firstElementChild as HTMLElement
    map.getBoundingClientRect = () => ({ bottom: 700 }) as DOMRect
  })
  afterEach(() => vi.unstubAllGlobals())

  const show = (height: number, ...classes: string[]) => {
    attribution.className = ['maplibregl-ctrl-attrib', ...classes].join(' ')
    attribution.getBoundingClientRect = () => ({ top: 700 - height }) as DOMRect
    resized()
  }

  it('raises the controls only while they would cover the sources', () => {
    keepControlsAboveAttribution(map)
    show(20)
    expect(bottom()).toBe('')
    show(99.5)
    expect(bottom()).toBe('106px')
    show(74, 'maplibregl-compact', 'maplibregl-compact-show')
    expect(bottom()).toBe('80px')
    show(34, 'maplibregl-compact')
    expect(bottom()).toBe('')
  })

  it('leaves nothing behind', () => {
    const end = keepControlsAboveAttribution(map)
    show(100)
    end()
    expect(bottom()).toBe('')
    expect(ended).toHaveBeenCalledOnce()
  })

  it('does nothing for a map without sources', () => {
    attribution.remove()
    expect(() => keepControlsAboveAttribution(map)()).not.toThrow()
  })
})
