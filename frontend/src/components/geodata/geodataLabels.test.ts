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

  it('explains every failure code of the area steps in German and English', async () => {
    const codes = [
      'step_unavailable',
      'volume_not_configured',
      'source_fetch_failed',
      'cells_failed',
      'coverage_build_failed',
      'coverage_not_loaded',
      'routing_tiles_failed',
      'routing_rebuild_in_progress',
      'osm_remove_failed',
      'step_failed',
      'osm.enrichment.empty_extent',
    ]
    for (const lng of ['de', 'en']) {
      await i18n.changeLanguage(lng)
      for (const code of codes) {
        const text = areaErrorText({ code, params: { failed: 3, volume: 'dem' }, step: 'osm_import' })
        expect(text, `${lng}: ${code}`).not.toMatch(/Unbekannter Fehler|Unknown error|\{\{/)
        expect(text).not.toContain(code)
      }
    }
    expect(areaErrorText({ code: 'cells_failed', params: { failed: 1 } })).toContain('1 cell')
    expect(areaErrorText({ code: 'volume_not_configured', params: { volume: 'dem' } })).toContain('elevation')
  })

  it('resolves the message of a kept map file in every language', async () => {
    for (const lng of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(lng)
      expect(i18n.exists('geodata.source_remove.file_kept'), lng).toBe(true)
    }
  })

  it('falls back to the diagnostic message, then the code, for unknown codes', () => {
    expect(areaErrorText({ code: 'osm.import.future_code', message: 'boom' })).toBe('Fehler: boom')
    expect(areaErrorText({ code: 'osm.import.future_code' })).toBe('Unbekannter Fehler osm.import.future_code')
  })
})
