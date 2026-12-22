import { createRef } from 'react'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'

vi.mock('@/components/LayerPanel', () => ({ LayerPanel: () => null }))

import { MapLayerPicker } from './MapLayerPicker'

const layer = (key: string, name: string) =>
  ({ id: 1, key, name, role: 'base', scope: 'instance', is_system: true }) as MapLayer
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
})
