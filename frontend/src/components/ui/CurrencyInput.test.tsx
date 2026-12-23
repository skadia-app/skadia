import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { CurrencyInput } from './CurrencyInput'

const submit = vi.fn((event: React.FormEvent) => event.preventDefault())
const escaped = vi.fn()

function Field({ initial = '' }: { initial?: string }) {
  const [value, setValue] = useState(initial)
  return (
    <form onSubmit={submit} onKeyDown={event => event.key === 'Escape' && escaped()}>
      <label htmlFor="currency">Währung</label>
      <CurrencyInput id="currency" value={value} onChange={setValue} />
      <output>{value}</output>
    </form>
  )
}

const field = () => screen.getByRole<HTMLInputElement>('combobox', { name: 'Währung' })
const chosen = () => screen.getByRole('status').textContent

beforeEach(async () => {
  submit.mockClear()
  escaped.mockClear()
  await i18n.changeLanguage('de')
})

describe('CurrencyInput', () => {
  it('finds a currency by name, current ones before historical ones', () => {
    render(<Field />)
    fireEvent.focus(field())
    const labels = screen.getAllByRole('option').map(option => option.textContent)
    expect(labels.indexOf('Euro (EUR)')).toBeLessThan(labels.indexOf('Deutsche Mark (DEM)'))
    fireEvent.change(field(), { target: { value: 'franken' } })
    fireEvent.click(screen.getByRole('option', { name: 'Schweizer Franken (CHF)' }))
    expect(chosen()).toBe('CHF')
    expect(field().value).toBe('Schweizer Franken (CHF)')
  })

  it('takes a typed code on Enter and on leaving, without submitting the form', () => {
    render(<Field initial="EUR" />)
    fireEvent.focus(field())
    fireEvent.change(field(), { target: { value: 'chf' } })
    expect(fireEvent.keyDown(field(), { key: 'Enter' })).toBe(false)
    expect(chosen()).toBe('CHF')
    fireEvent.click(field())
    fireEvent.change(field(), { target: { value: 'sek' } })
    fireEvent.blur(field())
    expect(chosen()).toBe('SEK')
  })

  it('keeps the value for an unknown code, and Escape closes only the list', () => {
    render(<Field initial="EUR" />)
    fireEvent.focus(field())
    fireEvent.change(field(), { target: { value: 'ABC' } })
    expect(screen.queryAllByRole('option')).toHaveLength(0)
    fireEvent.keyDown(field(), { key: 'Escape' })
    expect(escaped).not.toHaveBeenCalled()
    expect(field().value).toBe('Euro (EUR)')
    expect(chosen()).toBe('EUR')
  })

  it('refuses a stored text that is no currency at the field', () => {
    render(<Field initial="Euro" />)
    expect(field().getAttribute('aria-invalid')).toBe('true')
    expect(document.getElementById(field().getAttribute('aria-describedby')!)?.textContent).toMatch(/„Euro“/)
  })
})
