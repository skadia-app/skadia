import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { Section } from './fields'

it('turns the arrow of a section only while that section itself is open', () => {
  render(
    <Section title="Outer" open>
      <Section title="Inner">Content</Section>
    </Section>,
  )
  const arrow = (title: string) => screen.getByText(title).closest('summary')!.querySelector('svg')!
  const inner = screen.getByText('Inner').closest('details')!
  expect(arrow('Outer').classList.contains('rotate-90')).toBe(true)
  expect(arrow('Inner').getAttribute('class')).not.toMatch(/rotate-90/)
  inner.open = true
  fireEvent(inner, new Event('toggle'))
  expect(arrow('Inner').classList.contains('rotate-90')).toBe(true)
})
