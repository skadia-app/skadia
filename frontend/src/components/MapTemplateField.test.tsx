import '@testing-library/jest-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapArea } from '@/lib/mapLayerArea'
import { emptyLayerForm, type MapLayerForm } from '@/lib/mapLayerForm'
import { MAP_LAYER_TEMPLATES } from '@/lib/mapLayerTemplates'
import { formatDateOnly } from '@/lib/taskLabels'
import MapTemplateField from './MapTemplateField'

const BAVARIA: MapArea = [10.5, 47.5, 12.5, 49]
const shown = vi.hoisted(() => ({ area: null as MapArea | null }))
vi.mock('@/hooks/useShownMapArea', () => ({ useShownMapArea: () => shown.area }))
beforeEach(() => {
  shown.area = BAVARIA
})

function Form() {
  const [form, setForm] = useState<MapLayerForm>({
    ...emptyLayerForm('base'),
    source_kind: 'vector_style',
    name: 'Before',
    style_url: 'https://tiles.example.org/style.json',
  })
  return (
    <>
      <MapTemplateField id="template" form={form} onChange={setForm} />
      <button type="button" onClick={() => setForm({ ...form, url_template: `${form.url_template}?key=1` })}>
        change address
      </button>
      <button type="button" onClick={() => setForm({ ...form })}>
        render again
      </button>
      <output>{JSON.stringify(form)}</output>
    </>
  )
}

const choose = (id: string) =>
  fireEvent.change(screen.getByLabelText('Aus Vorlage (optional)'), { target: { value: id } })

describe('MapTemplateField', () => {
  it('replaces every field of the form', () => {
    render(<Form />)
    choose('bavariaNatureReserves')
    expect(JSON.parse(document.querySelector('output')?.textContent ?? '')).toMatchObject({
      name: 'Naturschutzgebiete Bayern',
      role: 'overlay',
      source_kind: 'raster_tiles',
      style_url: '',
      tile_size: 512,
      bounds_west: '8.799',
    })
  })

  it('names license, source and check date', () => {
    render(<Form />)
    choose('bavariaTopographic')
    expect(screen.getByRole('link', { name: 'CC BY 4.0' })).toHaveAttribute(
      'href',
      'https://creativecommons.org/licenses/by/4.0/',
    )
    expect(screen.getByRole('link', { name: 'Datenquelle' })).toBeInTheDocument()
    const { checked } = MAP_LAYER_TEMPLATES.find(template => template.id === 'bavariaTopographic')!
    expect(screen.getByText(`geprüft am ${formatDateOnly(checked)}`)).toBeInTheDocument()
  })

  const LIMITS = { hazards: /ersetzt keinen aktuellen Lagebericht/i, nature: /nicht rechtsverbindlich/ }
  it.each(MAP_LAYER_TEMPLATES)('shows the limits of $id in the form and on the map', ({ id, category, layer }) => {
    render(<Form />)
    choose(id)
    const { attribution } = JSON.parse(document.querySelector('output')?.textContent ?? '')
    if (category === 'hazards' || category === 'nature') {
      expect(screen.getByText(LIMITS[category], { selector: 'p' })).toBeInTheDocument()
      expect(attribution).toMatch(LIMITS[category])
    } else {
      expect(attribution).toBe(layer.attribution)
    }
  })

  it('says when the service refuses pages without HTTPS', () => {
    render(<Form />)
    choose('bavariaHiking')
    expect(screen.queryByText(/ohne HTTPS geöffnet/)).not.toBeInTheDocument()
    choose('bavariaRockfall')
    expect(window.location.protocol).toBe('http:')
    expect(screen.getByText(/ohne HTTPS geöffnet/)).toBeInTheDocument()
  })

  it('no longer names a template once the address is another one', () => {
    render(<Form />)
    choose('bavariaRockfall')
    fireEvent.click(screen.getByRole('button', { name: 'change address' }))
    expect(screen.getByLabelText('Aus Vorlage (optional)')).toHaveValue('')
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it('offers nothing for a section no template covers, and says so', () => {
    shown.area = [18, 59, 19, 60]
    render(<Form />)
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.getByText(/gibt es keine Vorlagen/)).toBeInTheDocument()
  })

  it('keeps the chosen template when the section is another one', () => {
    render(<Form />)
    choose('bavariaRockfall')
    shown.area = [18, 59, 19, 60]
    fireEvent.click(screen.getByRole('button', { name: 'render again' }))
    expect(screen.getByRole('combobox')).toHaveValue('bavariaRockfall')
    expect(screen.getAllByRole('option')).toHaveLength(2)
  })

  it('claims nothing while the section is not known yet', () => {
    shown.area = null
    render(<Form />)
    expect(screen.queryByText(/gibt es keine Vorlagen/)).not.toBeInTheDocument()
    expect(screen.getByRole('combobox')).toBeDisabled()
  })
})
