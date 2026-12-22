import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { UserMapLayer } from '@/api/mapLayers'
import { wms130 } from '@/test/wmsService'
import OverlayLegend from './OverlayLegend'

const layer = {
  name: 'Wetter',
  source_kind: 'raster_tiles',
  url_template: 'https://maps.example.org/wms?SERVICE=WMS&REQUEST=GetMap&LAYERS=rain,snow&BBOX={bbox-epsg-3857}',
} as UserMapLayer

const withLegend = (name: string) => `<Layer><Name>${name}</Name><Title>${name}</Title><Style><Name>s</Name>
  <LegendURL><Format>image/png</Format><OnlineResource xmlns:xlink="http://www.w3.org/1999/xlink"
  xlink:href="https://maps.example.org/${name}.png"/></LegendURL></Style></Layer>`

describe('OverlayLegend', () => {
  afterEach(() => vi.unstubAllGlobals())

  function show(answer: () => Promise<Response>) {
    const fetchMock = vi.fn(answer)
    vi.stubGlobal('fetch', fetchMock)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <OverlayLegend layer={layer} />
      </QueryClientProvider>,
    )
    expect(fetchMock).not.toHaveBeenCalled()
    const button = screen.getByRole('button', { name: 'Legende zu Wetter' })
    fireEvent.click(button)
    return { button, fetchMock }
  }
  const service = (layers: string) => async () => new Response(wms130({ layers: `<Layer>${layers}</Layer>` }))

  it('loads the images on request and names their layers when there are several', async () => {
    const { button, fetchMock } = show(service(withLegend('rain') + withLegend('snow')))
    const image = await screen.findByRole('img', { name: 'Legende zu rain' })
    expect(image).toHaveAttribute('src', 'https://maps.example.org/rain.png')
    expect(image).toHaveAttribute('referrerpolicy', 'no-referrer')
    expect(screen.getAllByRole('figure').map(figure => figure.textContent)).toEqual(['snow', 'rain'])
    const reveal = vi.fn()
    Element.prototype.scrollIntoView = reveal
    fireEvent.load(image)
    // The list stays where the user has moved it meanwhile.
    fireEvent.load(screen.getByRole('img', { name: 'Legende zu snow' }))
    expect(reveal).toHaveBeenCalledOnce()
    expect(screen.getByRole('group', { name: 'Legende zu Wetter' })).toHaveAttribute('tabindex', '0')
    fireEvent.error(image)
    expect(screen.getByRole('status')).toHaveTextContent('rain: Die Legende lässt sich gerade nicht laden.')
    expect(screen.getAllByRole('img')).toHaveLength(1)
    fireEvent.click(button)
    expect(screen.queryByRole('img')).not.toBeInTheDocument()
    fireEvent.click(button)
    expect(await screen.findByRole('img', { name: 'Legende zu rain' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('says when there is none', async () => {
    show(service('<Name>rain</Name>'))
    expect(await screen.findByText('Der Dienst bietet keine Legende.')).toBeInTheDocument()
  })

  it('says when the service does not answer', async () => {
    show(async () => {
      throw new TypeError('failed')
    })
    expect(await screen.findByText('Die Legende lässt sich gerade nicht laden.')).toBeInTheDocument()
  })
})
