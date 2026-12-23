import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { ScrollFade } from './ScrollFade'

function size(element: HTMLElement, scrollWidth: number, clientWidth: number) {
  Object.defineProperty(element, 'scrollWidth', { configurable: true, value: scrollWidth })
  Object.defineProperty(element, 'clientWidth', { configurable: true, value: clientWidth })
}

it('fades only the edges that hide more tabs and hides the native scrollbar', () => {
  render(
    <ScrollFade>
      <div>Tabs</div>
    </ScrollFade>,
  )
  const strip = screen.getByText('Tabs').parentElement as HTMLElement
  expect(strip.className).toContain('[scrollbar-width:none]')
  expect(strip.dataset.fadeEnd).toBeUndefined()

  size(strip, 600, 300)
  fireEvent.scroll(strip)
  expect(strip.dataset.fadeStart).toBeUndefined()
  expect(strip.dataset.fadeEnd).toBe('true')

  strip.scrollLeft = 300
  fireEvent.scroll(strip)
  expect(strip.dataset.fadeStart).toBe('true')
  expect(strip.dataset.fadeEnd).toBeUndefined()
})
