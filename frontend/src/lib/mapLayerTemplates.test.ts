import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { resources } from '@/i18n/resources'
import { formArea, layerFormValues, zoomLimitsInvalid } from '@/lib/mapLayerForm'
import { findMapLayerTemplate, MAP_LAYER_TEMPLATES, mapLayerTemplateForm } from '@/lib/mapLayerTemplates'
import { tileTemplateError, translateTileTemplate } from '@/lib/tileTemplate'

type TemplateTexts = Record<'names' | 'regions' | 'topics', Record<string, string>>

const TEXTS = Object.entries(resources).map(
  ([language, catalog]) => [language, catalog.mapLayerTemplates as TemplateTexts] as const,
)

describe('map layer templates', () => {
  it('have different ids and addresses', () => {
    expect(new Set(MAP_LAYER_TEMPLATES.map(template => template.id)).size).toBe(MAP_LAYER_TEMPLATES.length)
    for (const template of MAP_LAYER_TEMPLATES) {
      const { url_template } = template.layer
      expect(findMapLayerTemplate({ source_kind: 'raster_tiles', url_template })).toBe(template)
      expect(findMapLayerTemplate({ source_kind: 'vector_style', url_template })).toBeUndefined()
    }
  })

  describe.each(MAP_LAYER_TEMPLATES)('$id', template => {
    const form = mapLayerTemplateForm(template, i18n.t)

    it('can be saved as it is', () => {
      expect(tileTemplateError(form.url_template, false)).toBeNull()
      expect(translateTileTemplate(form.url_template)).toEqual({ template: form.url_template })
      expect(zoomLimitsInvalid(form, null)).toBe(false)
      expect(formArea(form).problem).toBeNull()
      expect(formArea(form).area).not.toBeNull()
      expect(layerFormValues(form)).toMatchObject({
        ...template.layer,
        attribution: form.attribution,
        source_kind: 'raster_tiles',
      })
    })

    it('names the rights holder and links the license', () => {
      expect(form.attribution).toMatch(/Bayerische Vermessungsverwaltung|Bayerisches Landesamt für Umwelt/)
      expect(form.attribution).toContain(`<a href="${template.license.url}">${template.license.name}</a>`)
      expect(new URL(template.license.url).protocol).toBe('https:')
      expect(new URL(template.source).protocol).toBe('https:')
      expect(template.checked).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    })

    it.each(TEXTS)('is translated (%s)', (language, { names, regions, topics }) => {
      const { attribution } = mapLayerTemplateForm(template, i18n.getFixedT(language))
      expect(attribution.startsWith(template.layer.attribution)).toBe(true)
      expect(attribution.length).toBeLessThanOrEqual(500)
      expect(names).toHaveProperty(template.id)
      expect(regions).toHaveProperty(template.region)
      expect(topics).toHaveProperty(template.topic)
    })
  })

  it('draw the higher hazard class on top of the lower one', () => {
    const layers = (id: string) =>
      new URL(MAP_LAYER_TEMPLATES.find(template => template.id === id)!.layer.url_template).searchParams.get('LAYERS')
    expect(layers('bavariaRockfall')).toBe('ghk_sturz_o_wald,ghk_sturz_m_wald')
    expect(layers('bavariaLandslides')).toBe('ghk_rutschanf,ghk_hang_extrem,ghk_tief_rutsch,ghk_hang')
  })

  it('leave no translated name without a template', () => {
    const ids = MAP_LAYER_TEMPLATES.map(template => template.id).sort()
    for (const [, { names }] of TEXTS) expect(Object.keys(names).sort()).toEqual(ids)
  })
})
