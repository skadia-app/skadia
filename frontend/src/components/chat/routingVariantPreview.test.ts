import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { type SupportedLanguage } from '@/i18n/languages'
import { sportLabel } from '@/lib/sportTaxonomy'
import { formatRoutingVariantPreview } from './routingVariantPreview'

describe('routing variant preview language', () => {
  it.each<[string, SupportedLanguage]>([
    ['de-DE', 'de'],
    ['en-US', 'en'],
    ['fr-FR', 'fr'],
    ['it-IT', 'it'],
    ['es-ES', 'es'],
    ['nl-NL', 'en'],
    ['DE-de', 'en'],
    ['', 'en'],
  ])('uses %s with the supported-language fallback', (locale, language) => {
    const t = i18n.getFixedT('en')
    const preview = formatRoutingVariantPreview({ predicates: [{ sport: 'cycling' }] }, t, locale)
    const label = sportLabel('cycling', '', { mode: 'withParent', language })
    expect(preview.split('\n')).toContain(`${t('routePlanner.profileEditor.sportMapping')}: ${label}`)
  })
})
