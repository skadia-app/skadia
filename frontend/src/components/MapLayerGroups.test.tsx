import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { MapLayerButtons } from './MapLayerGroups'

it('offers the base maps of each category and marks the one shown', () => {
  const layer = (key: string, category: MapLayer['category']) =>
    ({ id: 1, key, name: key, role: 'base', scope: 'instance', is_system: false, category }) as MapLayer
  const onSelect = vi.fn()
  render(
    <MapLayerButtons
      layers={[layer('Paths', 'topographic'), layer('Photo', 'aerial'), layer('Cycling', 'topographic')]}
      selectedKey="Cycling"
      onSelect={onSelect}
    />,
  )
  const names = (group: string) =>
    within(screen.getByRole('group', { name: group }))
      .getAllByRole('button')
      .map(button => button.textContent)
  expect(names('Topografie')).toEqual(['Paths', 'Cycling'])
  expect(names('Luftbild')).toEqual(['Photo'])
  expect(screen.getByRole('button', { name: 'Cycling' })).toHaveClass('bg-accent-DEFAULT')
  expect(screen.getByRole('button', { name: 'Photo' })).not.toHaveClass('bg-accent-DEFAULT')
  fireEvent.click(screen.getByRole('button', { name: 'Photo' }))
  expect(onSelect).toHaveBeenCalledExactlyOnceWith('Photo')
})
