import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import '@/i18n/i18n'
import { CareForm } from './controls'

it('keeps the buttons of a form in view while its fields scroll', () => {
  render(
    <CareForm onSubmit={vi.fn()} onClose={vi.fn()} problem="Still missing">
      <input aria-label="Field" />
    </CareForm>,
  )
  const footer = screen.getByRole('status').parentElement!
  expect(footer).toHaveClass('sticky', 'bottom-0')
  expect(footer).toContainElement(screen.getAllByRole('button').at(-1)!)
  expect(footer).not.toContainElement(screen.getByLabelText('Field'))
})
