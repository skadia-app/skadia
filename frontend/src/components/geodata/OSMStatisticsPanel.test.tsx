import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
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

  it('groups digits in the way of the app language', async () => {
    await i18n.changeLanguage('de')
    const { rerender } = render(<OSMStatisticsPanel status={status({ ways: 1234567 })} />)
    expect(screen.getByText('1.234.567')).toBeInTheDocument()
    await i18n.changeLanguage('en')
    rerender(<OSMStatisticsPanel status={status({ ways: 1234567 })} />)
    expect(screen.getByText('1,234,567')).toBeInTheDocument()
  })

  it('says when no map data is imported', () => {
    render(<OSMStatisticsPanel status={status({ has_data: false })} />)
    expect(screen.getByText('Keine OSM-Daten importiert.')).toBeInTheDocument()
  })
})
