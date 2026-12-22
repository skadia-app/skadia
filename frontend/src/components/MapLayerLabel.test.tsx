import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { i18n } from '@/i18n/i18n'
import { MapLayerLabel } from './MapLayerLabel'

const layer = { id: 1, key: 'sample', name: 'Sample', scope: 'instance', is_system: true } as MapLayer

describe('MapLayerLabel', () => {
  it('shows only the name of an instance map', () => {
    // An administrator's map is neither shipped nor the user's own.
    const { container } = render(
      <button>
        <MapLayerLabel layer={{ ...layer, is_system: false }} />
      </button>,
    )
    expect(screen.getByRole('button', { name: 'Sample' })).toBeVisible()
    expect(container.querySelector('svg')).toBeNull()
  })

  it('marks an own map for sighted users and screen readers', () => {
    const { container } = render(
      <button>
        <MapLayerLabel layer={{ ...layer, scope: 'user', is_system: false }} />
      </button>,
    )
    expect(screen.getByRole('button', { name: i18n.t('map.ownMapAria', { name: 'Sample' }) })).toBeVisible()
    expect(container.querySelector('svg')).not.toBeNull()
  })

  it('translates a built-in map only under the name it was installed with', () => {
    const { rerender } = render(<MapLayerLabel layer={{ ...layer, key: 'satellite', name: 'Satellit' }} />)
    expect(screen.getByText(i18n.t('map.baseLayers.satellite'))).toBeVisible()
    rerender(<MapLayerLabel layer={{ ...layer, key: 'satellite', name: 'Aerial 2030' }} />)
    expect(screen.getByText('Aerial 2030')).toBeVisible()
    rerender(<MapLayerLabel layer={{ ...layer, key: 'local', name: 'Lokal', is_system: false }} />)
    expect(screen.getByText('Lokal')).toBeVisible()
  })
})
