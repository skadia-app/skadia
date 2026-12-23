// Plain words and one word per thing in the texts of equipment and workshop.
import { describe, expect, it } from 'vitest'
import { resources } from './resources'

function texts(node: object, path = ''): [string, string][] {
  return Object.entries(node).flatMap(([key, value]) =>
    typeof value === 'string' ? [[`${path}${key}`, value.replace(/\{\{\w+\}\}/g, '')]] : texts(value, `${path}${key}.`),
  )
}

const retired: Record<keyof typeof resources, RegExp> = {
  de: /ISO-Code|Bezugsaktivität|Nutzungsanteil|Fassung|Kostenbuchung|Tiefenmeter|\bZahler\b|\bErbt\b|Aufbau (ist|geschlossen)/,
  en: /ISO code|\bpayer|\bposting|\banchor|\bInherit|cost (booking|entry|entries)/i,
  fr: /code ISO|\bpayeur|activités? de référence|\bHérit/i,
  it: /codice ISO|\bpagante|\bpagatore|attività di riferimento|\bEredit/i,
  es: /código ISO|\bpagador|actividad(es)? de referencia|\bHered/i,
}

/** Words that would name a thing of the glossary a second way. */
const secondWords: Record<keyof typeof resources, RegExp> = {
  de: /\bVerlauf\b(?! (von|der erfassten Messwerte))|Werkstattverlauf|Bezeichnung ein/,
  en: /\bcomponents?\b/i,
  fr: /\bcomposants?\b/i,
  it: /\bparti\b|sottopart|\b(tipo di|nuova|la|della|dalla) parte\b|\b(un|dal|nessun) pezzo\b|lo storico/i,
  es: /\bequipos?\b/i,
}

describe('equipment and workshop wording', () => {
  for (const [language, resource] of Object.entries(resources)) {
    const entries = texts(resource).filter(([key]) => /^(workshop\.|gear)/.test(key))

    it(`uses the agreed plain words in ${language}`, () => {
      expect(entries.length).toBeGreaterThan(100)
      expect(entries.filter(([, text]) => retired[language as keyof typeof resources].test(text))).toEqual([])
    })

    it(`names each thing one way in ${language}`, () => {
      expect(entries.filter(([, text]) => secondWords[language as keyof typeof resources].test(text))).toEqual([])
      const text = Object.fromEntries(texts(resource))
      expect(
        new Set(['history.title', 'home.tabs.history', 'parts.tabs.history'].map(key => text[`workshop.${key}`])).size,
      ).toBe(1)
      expect(text['navigation.gear']).toBe(text['gearPages.gearPage.title'])
    })

    it(`uses typographic quotation marks and apostrophes in ${language}`, () => {
      expect(entries.filter(([, text]) => /["']/.test(text))).toEqual([])
    })
  }
})
