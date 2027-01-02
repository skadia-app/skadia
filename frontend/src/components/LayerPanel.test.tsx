import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { BrowserRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { LayerPanel, type LayerPanelProps } from './LayerPanel'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import type { CoverageOverlayState } from '@/hooks/useCoverageOverlays'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type { OverlayStatus } from '@/lib/vectorOverlay'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/hooks/useSystemLayerVisibility', () => ({
  useSystemLayerVisibility: () => ({
    isLoading: false,
    visibility: () => ({
      enabled: true,
      defaultEnabledForNewUsers: false,
      defaultOpacity: null,
      label: null,
    }),
  }),
}))

const overlayState: MapOverlayState = {
  showAvalancheReports: false,
  showTrailClosures: false,
  showClimbingClosures: false,
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

const coverageState: CoverageOverlayState = {
  nature: { enabled: false, opacity: 50, layers: {} },
  noise: { enabled: false, opacity: 50, layers: {} },
  trafficUrban: { enabled: false, opacity: 50, layers: {} },
}

function userLayer(defaultOpacity: number): UserMapLayer {
  return {
    id: 1,
    name: 'User Overlay',
    role: 'overlay',
    source_kind: 'raster_tiles',
    url_template: 'https://tiles.example.test/{z}/{x}/{y}.png',
    default_opacity: defaultOpacity,
    enabled: true,
    sort_order: 0,
    proxy_through_backend: false,
    created_at: '',
    updated_at: '',
  }
}

const queries = new QueryClient()
const WithQueries = ({ children }: { children: ReactNode }) => (
  <QueryClientProvider client={queries}>{children}</QueryClientProvider>
)

function renderPanel(
  defaultOpacity: number,
  onPatch = vi.fn(),
  onLiveOpacityPreview = vi.fn(),
  overrides: Partial<UserMapLayer> = {},
  overlayStatus: LayerPanelProps['overlayStatus'] = {},
  systemOverlays: MapLayer[] = [],
  tooFarOut: LayerPanelProps['tooFarOut'] = new Set(),
  systemOverlayEnabled: LayerPanelProps['systemOverlayEnabled'] = {},
) {
  return render(
    <BrowserRouter>
      <LayerPanel
        open
        onOpenChange={vi.fn()}
        overlayState={overlayState}
        onOverlayChange={vi.fn()}
        coverageState={coverageState}
        onCoverageUpdate={vi.fn()}
        onCoverageToggleLayer={vi.fn()}
        systemOverlays={systemOverlays}
        systemOverlayEnabled={systemOverlayEnabled}
        systemOverlayOpacity={{}}
        onToggleSystemOverlay={vi.fn()}
        onSetSystemOverlayOpacity={vi.fn()}
        overlayStatus={overlayStatus}
        tooFarOut={tooFarOut}
        userOverlays={[{ ...userLayer(defaultOpacity), ...overrides }]}
        onPatchUserLayer={onPatch}
        onLiveOpacityPreview={onLiveOpacityPreview}
        layerEntries={[{ key: 'user-1', zone: 'below', maplibreIds: ['user-overlay-1'] }]}
        onMoveTo={vi.fn()}
      />
    </BrowserRouter>,
    { wrapper: WithQueries },
  )
}

describe('LayerPanel user opacity slider', () => {
  it('keeps the draft value during an active drag when parent props briefly stay stale', () => {
    const onPatch = vi.fn()
    const onLiveOpacityPreview = vi.fn()
    const { rerender } = renderPanel(80, onPatch, onLiveOpacityPreview)

    fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
    const slider = screen.getByLabelText('Deckkraft') as HTMLInputElement

    fireEvent.pointerDown(slider)
    fireEvent.change(slider, { target: { value: '55' } })

    rerender(
      <BrowserRouter>
        <LayerPanel
          open
          onOpenChange={vi.fn()}
          overlayState={overlayState}
          onOverlayChange={vi.fn()}
          coverageState={coverageState}
          onCoverageUpdate={vi.fn()}
          onCoverageToggleLayer={vi.fn()}
          systemOverlays={[]}
          systemOverlayEnabled={{}}
          systemOverlayOpacity={{}}
          onToggleSystemOverlay={vi.fn()}
          onSetSystemOverlayOpacity={vi.fn()}
          overlayStatus={{}}
          tooFarOut={new Set()}
          userOverlays={[userLayer(80)]}
          onPatchUserLayer={onPatch}
          onLiveOpacityPreview={onLiveOpacityPreview}
          layerEntries={[{ key: 'user-1', zone: 'below', maplibreIds: ['user-overlay-1'] }]}
          onMoveTo={vi.fn()}
        />
      </BrowserRouter>,
    )

    expect(slider.value).toBe('55')
    expect(onLiveOpacityPreview).toHaveBeenCalledWith(1, 55)
    expect(onPatch).not.toHaveBeenCalled()
  })

  it('commits the draft value even when live preview already updated the parent prop', () => {
    const onPatch = vi.fn()
    const onLiveOpacityPreview = vi.fn()
    const { rerender } = renderPanel(80, onPatch, onLiveOpacityPreview)

    fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
    const slider = screen.getByLabelText('Deckkraft') as HTMLInputElement

    fireEvent.pointerDown(slider)
    fireEvent.change(slider, { target: { value: '55' } })

    rerender(
      <BrowserRouter>
        <LayerPanel
          open
          onOpenChange={vi.fn()}
          overlayState={overlayState}
          onOverlayChange={vi.fn()}
          coverageState={coverageState}
          onCoverageUpdate={vi.fn()}
          onCoverageToggleLayer={vi.fn()}
          systemOverlays={[]}
          systemOverlayEnabled={{}}
          systemOverlayOpacity={{}}
          onToggleSystemOverlay={vi.fn()}
          onSetSystemOverlayOpacity={vi.fn()}
          overlayStatus={{}}
          tooFarOut={new Set()}
          userOverlays={[userLayer(55)]}
          onPatchUserLayer={onPatch}
          onLiveOpacityPreview={onLiveOpacityPreview}
          layerEntries={[{ key: 'user-1', zone: 'below', maplibreIds: ['user-overlay-1'] }]}
          onMoveTo={vi.fn()}
        />
      </BrowserRouter>,
    )
    fireEvent.pointerUp(screen.getByLabelText('Deckkraft'))

    expect(onPatch).toHaveBeenCalledTimes(1)
    expect(onPatch).toHaveBeenCalledWith(1, { default_opacity: 55 })
  })
})

describe('LayerPanel user layer address', () => {
  it('marks a user layer with a plain http address, with the explanation for screen readers', () => {
    renderPanel(80, vi.fn(), vi.fn(), { url_template: 'http://tiles.example.test/{z}/{x}/{y}.png' })
    const explanation = screen.getByText(/Braucht https-Adresse/)
    expect(explanation).toHaveClass('sr-only')
    expect(explanation).toHaveTextContent('Ändere die Adresse auf https://')
    expect(explanation.parentElement).toHaveAttribute('title', expect.stringContaining('https://'))
  })

  it('shows no mark for an https address', () => {
    renderPanel(80)
    expect(screen.queryByText(/Braucht https-Adresse/)).toBeNull()
  })
})

describe('LayerPanel overlay with a vector style', () => {
  const show = (status: Partial<OverlayStatus>, enabled = true) =>
    renderPanel(
      80,
      vi.fn(),
      vi.fn(),
      { source_kind: 'vector_style', enabled },
      { 'user-user-overlay-1': { loading: false, problem: null, missing: [], otherLayers: 0, ...status } },
    )

  it('says that the style is loading or why it cannot be shown', () => {
    const { unmount } = show({ loading: true })
    expect(screen.getByRole('status')).toHaveTextContent('Stil wird geladen …')
    unmount()
    show({ problem: 'no_style' })
    expect(screen.getByRole('status')).toHaveTextContent('Die Adresse liefert keinen MapLibre-Stil.')
  })

  it('names the missing parts with the options of the overlay', () => {
    show({ missing: ['labels', 'patterns'], otherLayers: 1 })
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
    expect(screen.getByRole('status')).toHaveTextContent(
      'Nicht gezeigt: Beschriftungen/Symbole, Muster und 1 weitere Ebene.',
    )
  })

  it('says nothing about an overlay that is switched off', () => {
    show({ problem: 'refused' }, false)
    expect(screen.queryByRole('status')).toBeNull()
  })
})

describe('LayerPanel legend', () => {
  it('offers the legend only for maps whose service can be asked', () => {
    const wms = { url_template: 'https://maps.example.test/wms?REQUEST=GetMap&LAYERS=a&BBOX={bbox-epsg-3857}' }
    const legend = () => screen.queryByRole('button', { name: 'Legende zu User Overlay' })
    const expand = () => fireEvent.click(screen.getByRole('button', { name: 'Optionen ausklappen' }))
    const { unmount } = renderPanel(80)
    expand()
    expect(legend()).not.toBeInTheDocument()
    unmount()
    renderPanel(80, vi.fn(), vi.fn(), wms)
    expect(legend()).not.toBeInTheDocument()
    expand()
    expect(legend()).toBeInTheDocument()
  })
})

describe('LayerPanel overlays of the installation', () => {
  const overlay = (id: number, name: string, category: MapLayer['category']): MapLayer => ({
    ...userLayer(1),
    id,
    name,
    category,
    key: `overlay-${id}`,
    scope: 'instance',
    is_system: false,
  })
  const groups = () =>
    screen.queryAllByRole('group').map(group => [
      group.getAttribute('aria-labelledby') &&
        document.getElementById(group.getAttribute('aria-labelledby')!)?.textContent,
      within(group)
        .getAllByText(/^Overlay \d$/)
        .map(name => name.textContent),
    ])

  it('lists them by category', () => {
    renderPanel(80, vi.fn(), vi.fn(), {}, {}, [
      overlay(1, 'Overlay 1', 'weather'),
      overlay(2, 'Overlay 2', 'nature'),
      overlay(3, 'Overlay 3', 'weather'),
    ])
    expect(groups()).toEqual([
      ['Wetter', ['Overlay 1', 'Overlay 3']],
      ['Natur', ['Overlay 2']],
    ])
  })

  it('needs no heading for a single category', () => {
    renderPanel(80, vi.fn(), vi.fn(), {}, {}, [overlay(1, 'Overlay 1', 'weather')])
    expect(screen.getByText('Overlay 1')).toBeInTheDocument()
    expect(groups()).toEqual([])
  })
})

describe('LayerPanel shipped weather maps', () => {
  const wind: MapLayer = {
    ...userLayer(100),
    id: 7,
    key: 'dwd_wind_forecast',
    name: 'Wind forecast',
    category: 'weather',
    scope: 'instance',
    is_system: true,
    url_template: 'https://maps.example.test/wms?REQUEST=GetMap&LAYERS=a&BBOX={bbox-epsg-3857}',
  }
  const NOTE = /In den Bergen nur eine Tendenz.*Halber Querstrich 9 km\/h, ganzer 19 km\/h, Dreieck 93 km\/h/
  const show = (map: MapLayer, enabled: boolean) =>
    renderPanel(80, vi.fn(), vi.fn(), {}, {}, [map], new Set(), { [map.key]: enabled })

  it('say what they show and what they cannot tell once they are on', () => {
    const { unmount } = show(wind, false)
    expect(screen.queryByText(NOTE)).not.toBeInTheDocument()
    unmount()
    show(wind, true)
    expect(screen.getByRole('checkbox', { name: 'Windprognose' })).toBeInTheDocument()
    expect(screen.getByText(NOTE)).toBeInTheDocument()
  })

  it('have no legend button when the service has nothing to show', () => {
    show(wind, true)
    for (const button of screen.getAllByRole('button', { name: 'Optionen ausklappen' })) fireEvent.click(button)
    expect(screen.queryByRole('button', { name: /^Legende/ })).not.toBeInTheDocument()
  })

  it('are not mixed up with a map of the administrator', () => {
    show({ ...wind, is_system: false }, true)
    expect(screen.getByRole('checkbox', { name: 'Wind forecast' })).toBeInTheDocument()
    expect(screen.queryByText(NOTE)).not.toBeInTheDocument()
  })
})

describe('LayerPanel zoom hint', () => {
  const HINT = 'Erst beim Heranzoomen sichtbar.'
  const show = (enabled: boolean, tooFarOut: string[]) =>
    renderPanel(80, vi.fn(), vi.fn(), { enabled }, {}, [], new Set(tooFarOut))

  it('stands below a layer that is on and shows nothing yet', () => {
    show(true, ['user-1'])
    expect(screen.getByText(HINT)).toBeInTheDocument()
  })

  it('is missing below a layer that is off or visible', () => {
    show(false, ['user-1'])
    show(true, ['user-2'])
    expect(screen.queryByText(HINT)).not.toBeInTheDocument()
  })
})
