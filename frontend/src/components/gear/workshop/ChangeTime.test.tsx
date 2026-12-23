import { act, fireEvent, render, screen, within } from '@testing-library/react'
import i18n from 'i18next'
import { useState } from 'react'
import { expect, it } from 'vitest'
import { ChangeTime, type ChangeTimeValue } from './ChangeTime'

function TestEditor() {
  const [value, onChange] = useState<ChangeTimeValue>({
    mode: 'date',
    date: '2025-10-26',
    time: '02:30',
  })
  return <ChangeTime zone="Europe/Berlin" value={value} onChange={onChange} />
}

it('keeps both offsets available after a choice and lets the user correct it', async () => {
  await act(async () => {
    await i18n.changeLanguage('de')
  })
  const { container, unmount } = render(<TestEditor />)
  try {
    const selector = screen.getByRole('combobox', { name: 'UTC-Abweichung' })
    expect(within(selector).getAllByRole('option')).toHaveLength(3)
    fireEvent.change(selector, { target: { value: '7200' } })
    expect(container.querySelector('time')?.dateTime).toBe('2025-10-26T00:30:00.000Z')
    fireEvent.change(selector, { target: { value: '3600' } })
    expect(container.querySelector('time')?.dateTime).toBe('2025-10-26T01:30:00.000Z')
  } finally {
    unmount()
    await act(async () => {
      await i18n.changeLanguage('en')
    })
  }
})

function Editor({ initial }: { initial: ChangeTimeValue }) {
  const [value, onChange] = useState<ChangeTimeValue>(initial)
  return <ChangeTime zone="UTC" value={value} onChange={onChange} />
}

it('asks for the time to the minute and prefills it from now without seconds', () => {
  const { container } = render(<Editor initial={{ mode: 'now' }} />)
  fireEvent.change(screen.getByRole('combobox'), { target: { value: 'date' } })
  const input = container.querySelector<HTMLInputElement>('input[type="time"]')
  expect(input?.step).toBe('60')
  expect(input?.value).toMatch(/^\d\d:\d\d$/)
  expect(container.textContent).not.toMatch(/seconds/i)
})

it('keeps the seconds of a time that carries them', () => {
  const { container } = render(<Editor initial={{ mode: 'date', date: '2026-03-02', time: '10:15:42' }} />)
  const input = container.querySelector<HTMLInputElement>('input[type="time"]')
  expect(input?.step).toBe('1')
  expect(input?.value).toBe('10:15:42')
  expect(container.querySelector('time')?.dateTime).toBe('2026-03-02T10:15:42.000Z')
})

it('says that the records of the chosen time are being read, next to that time', () => {
  const value: ChangeTimeValue = { mode: 'date', date: '2025-10-01', time: '10:00' }
  const view = (loading: boolean) => <ChangeTime zone="UTC" value={value} onChange={() => {}} loading={loading} />
  const { container, rerender } = render(view(true))
  expect(container.querySelector('time')?.parentElement).toContainElement(screen.getByRole('status'))
  rerender(view(false))
  expect(screen.queryByRole('status')).toBeNull()
})

it('does not call a date wrong that nobody has entered yet', () => {
  const { container } = render(<Editor initial={{ mode: 'dateOnly' }} />)
  const input = container.querySelector<HTMLInputElement>('input[type="date"]') as HTMLInputElement
  expect(screen.queryByRole('status')).toBeNull()
  expect(input).toHaveAttribute('aria-invalid', 'false')
  fireEvent.change(input, { target: { value: '2025-01-10' } })
  fireEvent.change(input, { target: { value: '' } })
  expect(screen.getByRole('status')).toBeInTheDocument()
  expect(input).toHaveAttribute('aria-invalid', 'true')
})
