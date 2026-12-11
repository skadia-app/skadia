import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { OSMStatus } from '@/api/osm'
import { OSMStatisticsPanel } from './OSMStatisticsPanel'

function status(overrides: Partial<OSMStatus> = {}): OSMStatus {
  return {
    has_data: true,
    categories: {},
    ways: 0,
    lifts: 0,
    pistes: 0,
    waterways: 0,
    forests: 0,
    glaciers: 0,
    wetlands: 0,
    routes: 0,
    boundaries: 0,
    landuse: 0,
    railways: 0,
    ...overrides,
  }
}

describe('OSMStatisticsPanel', () => {
  it('uses a generic label for unknown categories', () => {
    render(<OSMStatisticsPanel status={status({ categories: { summit: 2, custom_osm_key: 1 } })} />)
    expect(screen.getByText('Gipfel')).toBeInTheDocument()
    expect(screen.getByText('Unbekannte Kategorie')).toBeInTheDocument()
    expect(screen.queryByText('custom_osm_key')).not.toBeInTheDocument()
  })

  it('says when no map data is imported', () => {
    render(<OSMStatisticsPanel status={status({ has_data: false })} />)
    expect(screen.getByText('Keine OSM-Daten importiert.')).toBeInTheDocument()
  })
})
