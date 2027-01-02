import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useHashJump } from './useHashJump'

let observed: Map<Element, () => void>
const scrollIntoView = vi.fn()

beforeEach(() => {
  observed = new Map()
  scrollIntoView.mockClear()
  Element.prototype.scrollIntoView = scrollIntoView
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(private readonly changed: () => void) {}
      observe(element: Element) {
        observed.set(element, this.changed)
      }
      disconnect() {
        observed.clear()
      }
    },
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
})

function Target() {
  useHashJump('target')
  return <div id="target" tabIndex={-1} />
}

it('follows the target when something far above it grows, until the user moves on', () => {
  render(
    <MemoryRouter initialEntries={['/page#target']}>
      <main>
        <section>
          <Target />
        </section>
      </main>
    </MemoryRouter>,
  )
  expect(document.getElementById('target')).toHaveFocus()
  expect(scrollIntoView).toHaveBeenCalledTimes(1)

  const grow = observed.get(screen.getByRole('main'))
  expect(grow).toBeDefined()
  act(() => grow?.())
  expect(scrollIntoView).toHaveBeenCalledTimes(2)

  fireEvent.wheel(window)
  expect(observed.size).toBe(0)
})
