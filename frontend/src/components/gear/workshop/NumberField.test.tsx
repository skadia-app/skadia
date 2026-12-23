import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { NumberField } from './NumberField'

const onChange = vi.fn()

function Field({ initial = '', ...props }: { initial?: string; whole?: boolean; min?: number; max?: number }) {
  const [value, setValue] = useState(initial)
  return (
    <NumberField
      aria-label="Grenze"
      value={value}
      onChange={next => {
        onChange(next)
        setValue(next)
      }}
      {...props}
    />
  )
}
const field = () => screen.getByLabelText<HTMLInputElement>('Grenze')
const type = (value: string) => fireEvent.change(field(), { target: { value } })

beforeEach(async () => {
  onChange.mockClear()
  await i18n.changeLanguage('de')
})

it('reports the number for both decimal separators and keeps the typed text', () => {
  render(<Field />)
  type('1,50')
  expect(onChange).toHaveBeenLastCalledWith('1.5')
  expect(field()).toHaveValue('1,50')
  expect(field().validity.valid).toBe(true)
})

it('shows a stored number in the notation of the language', () => {
  render(<Field initial="2000.5" />)
  expect(field()).toHaveValue('2000,5')
})

it('says how it reads a point that may group thousands', () => {
  render(<Field />)
  type('2.000')
  expect(onChange).toHaveBeenLastCalledWith('2')
  expect(screen.getByRole('status')).toHaveTextContent('2')
})

it('takes no separator in a whole number', () => {
  render(<Field whole min={1} />)
  type('2.000')
  expect(field().validationMessage).toBe('Gib eine ganze Zahl ohne Punkt oder Komma ein.')
  type('0')
  expect(field().validationMessage).toBe('Gib mindestens 1 ein.')
  type('2000')
  expect(onChange).toHaveBeenLastCalledWith('2000')
  expect(field().validity.valid).toBe(true)
})

it('rejects text that is no number and values beyond the maximum', () => {
  render(<Field max={12.5} />)
  type('1.234,5')
  expect(field().validationMessage).toBe('Gib eine Zahl ein.')
  type('13')
  expect(field().validationMessage).toBe('Gib höchstens 12,5 ein.')
})

it('keeps unfinished text when its owner only stores numbers', () => {
  render(<NumberField aria-label="Grenze" signed value="" onChange={() => {}} />)
  type('-')
  expect(field()).toHaveValue('-')
})
