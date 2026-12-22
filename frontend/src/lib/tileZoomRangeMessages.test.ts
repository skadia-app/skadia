import { describe, expect, it } from 'vitest'
import de from '../i18n/locales/de.json'
import en from '../i18n/locales/en.json'
import fr from '../i18n/locales/fr.json'
import itLocale from '../i18n/locales/it.json'
import es from '../i18n/locales/es.json'

describe('quadkey zoom range explanation', () => {
  it.each([
    [de, 'Quadkey-Adressen beginnen bei Zoomstufe 1; die höchste Zoomstufe muss daher mindestens 1 sein.'],
    [en, 'Quadkey addresses start at zoom level 1, so the maximum zoom must be at least 1.'],
    [fr, 'Les adresses quadkey commencent au niveau de zoom 1 ; le zoom maximal doit donc être au moins égal à 1.'],
    [itLocale, 'Gli indirizzi quadkey iniziano dal livello di zoom 1, quindi lo zoom massimo deve essere almeno 1.'],
    [es, 'Las direcciones quadkey empiezan en el nivel de zoom 1, por lo que el zoom máximo debe ser al menos 1.'],
  ] as const)('explains the minimum supported quadkey zoom', (messages, explanation) => {
    expect(messages.mapLayers.saveErrors.invalid_zoom_range).toContain(explanation)
  })
})
