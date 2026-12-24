import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import ConfirmModal from './ConfirmModal'

it('is announced by its question, also with a second one open', () => {
  const dialog = (title: string) => <ConfirmModal title={title} message="…" onConfirm={() => {}} onClose={() => {}} />
  render(
    <>
      {dialog('Delete the example?')}
      {dialog('Discard the example?')}
    </>,
  )
  expect(screen.getByRole('dialog', { name: 'Delete the example?' })).toBeInTheDocument()
  expect(screen.getByRole('dialog', { name: 'Discard the example?' })).toBeInTheDocument()
})
