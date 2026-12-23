import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { LocalizedString } from '@/lib/generatedGearSchema'
import { Name } from './controls'

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

function rename(value: LocalizedString, text: string) {
  const change = vi.fn()
  render(<Name label="Name" value={value} onChange={change} />)
  fireEvent.change(screen.getByLabelText('Name'), { target: { value: text } })
  return change.mock.lastCall?.[0]
}

it('renames an entry with one name in every language it has', () => {
  expect(rename({ de: 'Reise', en: 'Reise', fr: 'Reise' }, 'Travel')).toEqual({
    de: 'Travel',
    en: 'Travel',
    fr: 'Travel',
  })
})

it('keeps translations that differ', () => {
  expect(rename({ de: 'Reise', en: 'Trip' }, 'Travel')).toEqual({ de: 'Reise', en: 'Travel' })
})
