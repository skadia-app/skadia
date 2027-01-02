import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import ChatInput from './ChatInput'

const field = () => screen.getByRole<HTMLTextAreaElement>('textbox')

it('sends with Enter, starts a new line with Shift+Enter and is empty afterwards', async () => {
  const onSend = vi.fn().mockResolvedValue(true)
  render(<ChatInput onSend={onSend} />)
  expect(screen.getByRole('button', { name: 'Senden' })).toBeDisabled()
  await userEvent.type(field(), ' Wie war{Shift>}{Enter}{/Shift}die Woche? {Enter}')
  expect(onSend).toHaveBeenCalledExactlyOnceWith('Wie war\ndie Woche?')
  expect(field()).toHaveValue('')
  await userEvent.type(field(), '  {Enter}')
  expect(onSend).toHaveBeenCalledOnce()
})

it('takes as many characters as the API', () => {
  render(<ChatInput onSend={async () => true} />)
  expect(field()).toHaveAttribute('maxlength', '4000')
  fireEvent.change(field(), { target: { value: 'x'.repeat(1_234) } })
  expect(screen.getByText('1234/4000')).toBeInTheDocument()
})

it('offers to cancel while an answer is on its way', async () => {
  const onCancel = vi.fn()
  render(<ChatInput onSend={async () => true} onCancel={onCancel} disabled />)
  expect(field()).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: 'Antwort abbrechen' }))
  expect(onCancel).toHaveBeenCalledOnce()
})
