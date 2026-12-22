import { createRef } from 'react'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'

vi.mock('@/components/LayerPanel', () => ({ LayerPanel: () => null }))

import { MapLayerPicker } from './MapLayerPicker'

const layer = (key: string, name: string, extra: Partial<MapLayer> = {}) =>
  ({ id: 1, key, name, role: 'base', scope: 'instance', is_system: true, ...extra }) as MapLayer
const [requested, offline] = [layer('sample', 'Sample'), layer('offline', 'Offline')]

describe('MapLayerPicker', () => {
  it('highlights the chosen map, also while the offline map replaces it', () => {
    const catalog = {
      layer: offline,
      selectedKey: requested.key,
      baseLayers: [requested, offline],
      disabledLayers: [],
      isFallbackActive: true,
    } as unknown as UseBaseMapStyleResult
    render(
      <MapLayerPicker
        catalog={catalog}
        setBaseStyle={vi.fn()}
        panel={{} as never}
        baseStylesCollapsed={false}
        baseStylesFullRowRef={createRef()}
        collapsedRowRef={createRef()}
      />,
    )
    expect(screen.getByRole('button', { name: 'Sample' })).toHaveClass('bg-accent-DEFAULT')
    expect(screen.getByRole('button', { name: 'Offline' })).not.toHaveClass('bg-accent-DEFAULT')
  })

  it.each([
    ['row', false],
    ['menu', true],
  ])('groups the maps by category in the %s', (_, collapsed) => {
    const catalog = {
      selectedKey: 'a',
      baseLayers: [
        layer('photo', 'Photo', { category: 'aerial' }),
        layer('a', 'Paths', { category: 'topographic' }),
        layer('old', 'Old'),
        layer('b', 'Cycling', { category: 'topographic' }),
      ],
      disabledLayers: [
        { layer: layer('off', 'Offline', { category: 'topographic' }), missingCapability: 'offline_map' },
        { layer: layer('over', 'Overlay', { role: 'overlay', category: 'nature' }), missingCapability: 'x' },
      ],
    } as unknown as UseBaseMapStyleResult
    const setBaseStyle = vi.fn()
    const { container } = render(
      <MapLayerPicker
        catalog={catalog}
        setBaseStyle={setBaseStyle}
        panel={{} as never}
        baseStylesCollapsed={collapsed}
        baseStylesFullRowRef={createRef()}
        collapsedRowRef={createRef()}
      />,
    )
    // The row stays in the page while the menu is offered instead.
    const picker = within(collapsed ? (container.lastElementChild as HTMLElement) : container)
    if (collapsed) fireEvent.click(picker.getByRole('button', { name: 'Paths' }))
    const groups = picker.getAllByRole('group')
    expect(
      groups.map(group =>
        within(group)
          .getAllByRole('button')
          .map(button => button.textContent),
      ),
    ).toEqual([['Photo'], ['Paths', 'Cycling', 'Offline'], ['Old']])
    expect(picker.getByRole('group', { name: 'Topografie' })).toBe(groups[1])
    expect(within(groups[1]).getByRole('button', { name: 'Offline' })).toBeDisabled()
    fireEvent.click(within(groups[0]).getByRole('button', { name: 'Photo' }))
    expect(setBaseStyle).toHaveBeenCalledExactlyOnceWith('photo')
  })
})
