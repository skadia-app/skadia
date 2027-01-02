import { createRef } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { type MapView, ViewModeMenu, ViewModePicker } from './ViewModePicker'

it.each<[MapView, MapView]>([
  ['tracks', 'heatmap'],
  ['heatmap', 'shared'],
  ['shared', 'heatmap'],
])('goes from %s to %s with a click on the heatmap', (view, next) => {
  const onSelect = vi.fn()
  render(
    <ViewModePicker
      viewModeGroupRef={createRef()}
      collapsed={false}
      view={view}
      onSelect={onSelect}
      isMapTilesLoading={false}
    />,
  )
  const heatmap = screen.getByRole('button', { name: new RegExp('^' + i18n.t('map.viewModes.heatmap')) })
  expect(heatmap).toHaveAttribute('aria-pressed', String(view !== 'tracks'))
  fireEvent.click(heatmap)
  expect(onSelect).toHaveBeenCalledExactlyOnceWith(next)
})

it('offers both heatmaps by name in the menu of a narrow map', () => {
  const onSelect = vi.fn()
  render(<ViewModeMenu view="shared" onSelect={onSelect} />)
  const label = i18n.t('map.viewModes.heatmapShared')
  const trigger = screen.getByRole('button', { name: i18n.t('map.viewModes.label') + ':' + label })
  fireEvent.click(trigger)
  expect(screen.getByRole('button', { name: label })).toHaveAttribute('aria-pressed', 'true')
  fireEvent.keyDown(document, { key: 'Escape' })
  expect(trigger).toHaveAttribute('aria-expanded', 'false')
  fireEvent.click(trigger)
  const choice = screen.getByRole('button', { name: i18n.t('map.viewModes.heatmap') })
  choice.focus()
  fireEvent.click(choice)
  expect(trigger).toHaveFocus()
  expect(onSelect).toHaveBeenCalledExactlyOnceWith('heatmap')
  expect(trigger).toHaveAttribute('aria-expanded', 'false')
})
