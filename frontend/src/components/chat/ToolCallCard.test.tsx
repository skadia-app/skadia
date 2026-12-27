import '@testing-library/jest-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import de from '@/i18n/locales/de.json'
import en from '@/i18n/locales/en.json'
import es from '@/i18n/locales/es.json'
import fr from '@/i18n/locales/fr.json'
import itLocale from '@/i18n/locales/it.json'
import ToolCallCard from './ToolCallCard'

describe('ToolCallCard', () => {
  it('shows the localized invalid_input reason and hides technical summaries', () => {
    render(
      <ToolCallCard
        call={{
          call_index: 1,
          tool: 'update_gear_metadata',
          outcome: 'failed',
          reason_code: 'invalid_input',
          result: 'internal detail',
        }}
        active={false}
        waiting={false}
      />,
    )

    const toggle = screen.getByRole('button', { name: /update_gear_metadata.*Fehlgeschlagen/ })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(toggle)
    expect(screen.getByText(de.chatPage.toolCard.reason.invalid_input)).toBeInTheDocument()
    expect(screen.queryByText('internal detail')).not.toBeInTheDocument()
  })

  it('keeps the previous display when no reason_code is stored', () => {
    render(
      <ToolCallCard
        call={{
          call_index: 1,
          tool: 'update_gear_metadata',
          outcome: 'failed',
          result: 'hidden detail',
        }}
        active={false}
        waiting={false}
      />,
    )

    const button = screen.getByRole('button', { name: /update_gear_metadata.*Fehlgeschlagen/ })
    expect(button).toBeDisabled()
    expect(button).not.toHaveAttribute('aria-expanded')
  })

  it('provides invalid_input reason translations in all five locales', () => {
    for (const catalog of [de, en, fr, itLocale, es]) {
      expect(catalog.chatPage.toolCard.reason.invalid_input.trim().length).toBeGreaterThan(0)
    }
  })
})
