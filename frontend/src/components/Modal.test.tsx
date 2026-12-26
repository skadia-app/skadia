import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { createPortal } from 'react-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ModalProvider, useModal } from '@/lib/modal'
import { ModalContainer } from './Modal'
import { ModalShell } from './ui/ModalShell'

function Sheet({ onDelete }: { onDelete: () => void }) {
  const [open, setOpen] = useState(true)
  const { openModal, openPromptModal } = useModal()
  if (!open) return null
  return createPortal(
    <ModalShell ariaLabel="Part" onClose={() => setOpen(false)}>
      <button
        type="button"
        onClick={() =>
          openModal({
            title: 'Delete photo?',
            message: 'It cannot be restored.',
            buttons: [
              { label: 'Keep', variant: 'default', onClick: () => {} },
              { label: 'Delete', variant: 'destructive', onClick: onDelete },
            ],
          })
        }
      >
        Remove
      </button>
      <button type="button" onClick={() => openPromptModal({ title: 'New name', onConfirm: onDelete })}>
        Rename
      </button>
    </ModalShell>,
    document.body,
  )
}

function show() {
  const onDelete = vi.fn()
  render(
    <ModalProvider>
      <ModalContainer />
      <Sheet onDelete={onDelete} />
    </ModalProvider>,
  )
  return onDelete
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

it('covers the dialog that asked, keeps Tab inside and returns the focus on Escape', () => {
  const onDelete = show()
  const remove = screen.getByRole('button', { name: 'Remove' })
  remove.focus()
  fireEvent.click(remove)

  const sheet = screen.getByRole('dialog', { name: 'Part' })
  const confirmation = screen.getByRole('dialog', { name: 'Delete photo?' })
  expect(confirmation).toHaveAccessibleDescription('It cannot be restored.')
  // Equal depth: the later element in the document is on top.
  expect(sheet.compareDocumentPosition(confirmation) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

  const keep = screen.getByRole('button', { name: 'Keep' })
  expect(keep).toHaveFocus()
  expect(keep).toHaveClass('bg-accent-DEFAULT')
  expect(keep.style.backgroundColor).toBe('')
  expect(screen.getByRole('button', { name: 'Delete' })).toHaveClass('bg-red-600', 'hover:bg-red-700')
  fireEvent.keyDown(keep, { key: 'Tab', shiftKey: true })
  expect(screen.getByRole('button', { name: 'Delete' })).toHaveFocus()

  fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' })
  expect(screen.queryByRole('dialog', { name: 'Delete photo?' })).not.toBeInTheDocument()
  expect(sheet).toBeInTheDocument()
  expect(remove).toHaveFocus()
  expect(onDelete).not.toHaveBeenCalled()
})

it('shows a question for a value above the dialog and submits it with Enter', () => {
  const onConfirm = show()
  fireEvent.click(screen.getByRole('button', { name: 'Rename' }))
  const input = screen.getByRole('textbox')
  expect(screen.getByRole('dialog', { name: 'New name' })).toContainElement(input)
  expect(input).toHaveFocus()
  const confirm = screen.getByRole('button', { name: 'OK' })
  expect(confirm).toHaveClass('bg-accent-DEFAULT')
  expect(confirm.style.backgroundColor).toBe('')
  fireEvent.change(input, { target: { value: 'Spare' } })
  fireEvent.keyDown(input, { key: 'Enter' })
  expect(onConfirm).toHaveBeenCalledWith('Spare')
})
