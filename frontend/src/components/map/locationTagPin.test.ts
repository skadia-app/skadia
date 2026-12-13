import { describe, expect, it } from 'vitest'
import { createLocationTagPinElement } from './locationTagPin'

const INJECTED = 'red;background-image:url(https://example.invalid/x)'

function parts(pin: ReturnType<typeof createLocationTagPinElement>) {
  const { el, inner } = pin
  expect(el.firstElementChild).toBe(inner)
  return { el, inner, circle: inner.children[0] as HTMLElement, tail: inner.children[1] as HTMLElement }
}

describe('createLocationTagPinElement', () => {
  it('draws the pin in the tag color', () => {
    const { el, circle, tail } = parts(
      createLocationTagPinElement({
        id: 't1',
        name: 'Example',
        color: '#10B981',
        activity_count: 3,
        hasZone: true,
      }),
    )
    expect(el.dataset.tagId).toBe('t1')
    expect(circle.style.backgroundColor).toBe('rgb(16, 185, 129)')
    expect(circle.style.boxShadow).toContain('rgb(16, 185, 129)')
    expect(tail.style.borderTopColor).toBe('rgb(16, 185, 129)')
    expect(circle.textContent).toBe('3')
  })

  it('uses the default color for a stored value that is not a hex color', () => {
    for (const color of [INJECTED, '', null, undefined]) {
      const { el, inner, circle, tail } = parts(
        createLocationTagPinElement({ id: 't2', name: 'example', color, activity_count: 0, hasZone: true }),
      )
      for (const node of [el, inner, circle, tail]) {
        const style = node.getAttribute('style') ?? ''
        expect(style).not.toContain('example.invalid')
        expect(node.style.backgroundImage).toBe('')
      }
      expect(circle.style.backgroundColor).toBe('rgb(99, 102, 241)')
      expect(tail.style.borderTopColor).toBe('rgb(99, 102, 241)')
      expect(circle.textContent).toBe('E')
    }
  })
})
