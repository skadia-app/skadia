import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ViewModeMenu } from './ViewModePicker'

it('offers the views in the menu of a narrow map', () => {
  const onSelect = vi.fn()
  render(<ViewModeMenu view="tracks" onSelect={onSelect} />)
  const label = i18n.t('map.viewModes.tracks')
  const trigger = screen.getByRole('button', { name: i18n.t('map.viewModes.label') + label })
  fireEvent.click(trigger)
  expect(screen.getByRole('button', { name: label })).toHaveAttribute('aria-pressed', 'true')
  fireEvent.keyDown(document, { key: 'Escape' })
  expect(trigger).toHaveAttribute('aria-expanded', 'false')
  fireEvent.click(trigger)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.viewModes.heatmap') }))
  expect(onSelect).toHaveBeenCalledExactlyOnceWith('heatmap')
  expect(trigger).toHaveAttribute('aria-expanded', 'false')
})
