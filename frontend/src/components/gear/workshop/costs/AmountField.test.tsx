import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { AmountField } from './AmountField'

const onChange = vi.fn()

function Field({ initial = '', currency = '' }: { initial?: string; currency?: string }) {
  const [value, setValue] = useState(initial)
  return (
    <>
      <AmountField
        currency={currency}
        recorded={initial}
        value={value}
        onChange={next => {
          onChange(next)
          setValue(next)
        }}
      />
      <button type="button" onClick={() => setValue('')}>
        reset
      </button>
    </>
  )
}
const field = () => screen.getByRole<HTMLInputElement>('textbox')
const type = (value: string) => fireEvent.change(field(), { target: { value } })

beforeEach(async () => {
  onChange.mockClear()
  await i18n.changeLanguage('en')
})

it('explains text that is no amount and echoes a doubtful one', () => {
  render(<Field />)
  type('12.34,5')
  expect(screen.getByRole('alert').textContent).toBe('Enter an amount such as 12.50.')
  expect(field().validity.valid).toBe(false)
  type('2,000')
  expect(screen.getByRole('status').textContent).toContain('2')
  type('2,000.50')
  expect(onChange).toHaveBeenLastCalledWith('2000.5')
  expect(field()).toHaveValue('2,000.50')
  expect(field().validity.valid).toBe(true)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('status')).toBeNull()
})

it('shows a stored amount in the notation of the language and does not question it', async () => {
  await i18n.changeLanguage('de')
  render(<Field initial="1.234" />)
  expect(field()).toHaveValue('1,234')
  expect(screen.queryByRole('status')).toBeNull()
  type('12,5')
  expect(onChange).toHaveBeenLastCalledWith('12.5')
  expect(field()).toHaveValue('12,5')
})

it('writes an amount with the decimals of its currency once it is left', async () => {
  await i18n.changeLanguage('de')
  const { rerender } = render(<Field key="euro" initial="20.5" currency="EUR" />)
  expect(field()).toHaveValue('20,50')
  type('7,5')
  expect(field()).toHaveValue('7,5')
  fireEvent.blur(field())
  expect(field()).toHaveValue('7,50')
  expect(onChange).toHaveBeenLastCalledWith('7.5')
  type('7,')
  fireEvent.blur(field())
  expect(field()).toHaveValue('7,')

  rerender(<Field key="yen" initial="1200" currency="JPY" />)
  expect(field()).toHaveValue('1200')
  rerender(<Field key="exact" initial="1.234" currency="EUR" />)
  expect(field()).toHaveValue('1,234')
})

it('keeps every digit and follows a new value from outside', () => {
  render(<Field />)
  type('12345678901234567890.123456789012345678')
  expect(onChange).toHaveBeenLastCalledWith('12345678901234567890.123456789012345678')
  type('abc')
  fireEvent.click(screen.getByRole('button', { name: 'reset' }))
  expect(field()).toHaveValue('')
})

it.each([
  ['EUR', '12.345', 'Amounts in EUR have at most 2 decimal places.', '12.34'],
  ['JPY', '1200.5', 'Amounts in JPY have no decimal places.', '1200'],
])('refuses more decimals than %s has', (currency, wrong, message, right) => {
  render(<Field currency={currency} />)
  type(wrong)
  expect(screen.getByRole('alert').textContent).toBe(message)
  type(right)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('accepts an amount recorded with more decimals until it is changed', () => {
  render(<Field initial="1.234" currency="EUR" />)
  expect(screen.queryByRole('alert')).toBeNull()
  type('1.235')
  expect(screen.getByRole('alert')).toBeTruthy()
})
