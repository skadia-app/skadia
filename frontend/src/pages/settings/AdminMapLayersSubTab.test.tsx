import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import AdminMapLayersSubTab from './AdminMapLayersSubTab'

vi.mock('@/components/admin/MapLayersAdminSection', () => ({
  MapLayersAdminSection: () => <div>MapLayersAdminSection</div>,
}))

vi.mock('@/components/admin/SystemLayerVisibilityAdminSection', () => ({
  SystemLayerVisibilityAdminSection: () => <div>SystemLayerVisibilityAdminSection</div>,
}))

vi.mock('@/components/admin/WeatherSourcesSection', () => ({ WeatherSourcesSection: () => null }))

describe('AdminMapLayersSubTab', () => {
  it('holds the map layers and their visibility', () => {
    render(<AdminMapLayersSubTab />)
    expect(screen.getByText('MapLayersAdminSection')).toBeInTheDocument()
    expect(screen.getByText('SystemLayerVisibilityAdminSection')).toBeInTheDocument()
  })

  it('leaves the tile server and the offline map to the Daten tab', () => {
    render(<AdminMapLayersSubTab />)
    expect(screen.queryByText(/Kachel-Server/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Offline/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Vektorkachel-Server/)).not.toBeInTheDocument()
  })

  it('leaves the geodata controls to the Daten tab', () => {
    render(<AdminMapLayersSubTab />)
    for (const gone of [
      /Import-Assistent/,
      /Alle Regionen aktualisieren/,
      /Lift-Segmente importieren/,
      /Automatische Updates/,
      /OSM-Geodaten/,
      /Routing-Dienste/,
    ]) {
      expect(screen.queryByText(gone)).not.toBeInTheDocument()
    }
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
  })
})
