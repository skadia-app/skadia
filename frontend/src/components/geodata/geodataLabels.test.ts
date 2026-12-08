import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { areaErrorText } from './geodataLabels'

describe('areaErrorText', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('localizes the pipeline failure codes of an import and an enrichment', () => {
    expect(areaErrorText({ code: 'osm.import.source_missing' })).toBe(
      'Die Kartendatei für den Import fehlt auf dem Server',
    )
    expect(areaErrorText({ code: 'osm.enrichment.empty_extent' })).toBe(
      'Anreichern nicht möglich: das Gebiet enthält keine Wege',
    )
    expect(areaErrorText({ code: 'osm.enrichment.spatial_failed', message: 'diagnostic' })).toBe(
      'Anreichern der Kartendaten fehlgeschlagen',
    )
  })

  it('falls back to the diagnostic message, then the code, for unknown codes', () => {
    expect(areaErrorText({ code: 'osm.import.future_code', message: 'boom' })).toBe('Fehler: boom')
    expect(areaErrorText({ code: 'osm.import.future_code' })).toBe('Unbekannter Fehler osm.import.future_code')
  })
})
