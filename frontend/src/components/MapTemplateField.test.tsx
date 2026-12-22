import '@testing-library/jest-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { emptyLayerForm, type MapLayerForm } from '@/lib/mapLayerForm'
import { MAP_LAYER_TEMPLATES } from '@/lib/mapLayerTemplates'
import { formatDateOnly } from '@/lib/taskLabels'
import MapTemplateField from './MapTemplateField'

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
  it.each(MAP_LAYER_TEMPLATES)('shows the limits of $id in the form and on the map', ({ id, topic, layer }) => {
    render(<Form />)
    choose(id)
    const { attribution } = JSON.parse(document.querySelector('output')?.textContent ?? '')
    if (topic === 'hazards' || topic === 'nature') {
      expect(screen.getByText(LIMITS[topic], { selector: 'p' })).toBeInTheDocument()
      expect(attribution).toMatch(LIMITS[topic])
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
})
