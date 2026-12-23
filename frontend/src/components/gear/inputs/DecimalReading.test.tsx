import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { DecimalReading } from './DecimalReading'

afterEach(async () => {
  await act(async () => {
    await i18n.changeLanguage('en')
  })
})

describe('DecimalReading', () => {
  it('shows how a possible thousands separator is read', async () => {
    await act(async () => {
      await i18n.changeLanguage('en')
    })
    const { rerender } = render(<DecimalReading text="1,234" />)
    expect(screen.getByRole('status')).toHaveTextContent('Read as 1.234')
    rerender(<DecimalReading text="1.234" />)
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('uses the decimal separator of the language', async () => {
    await act(async () => {
      await i18n.changeLanguage('de')
    })
    const { rerender } = render(<DecimalReading text="1.234" />)
    expect(screen.getByRole('status')).toHaveTextContent('Gelesen als 1,234')
    rerender(<DecimalReading text="1,25" />)
    expect(screen.queryByRole('status')).toBeNull()
  })
})
