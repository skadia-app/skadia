import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import de from '@/i18n/locales/de.json'
import en from '@/i18n/locales/en.json'
import es from '@/i18n/locales/es.json'
import fr from '@/i18n/locales/fr.json'
import it_ from '@/i18n/locales/it.json'

const sources = '../services/api/internal/workshop'

// The takeover describes its review points in one table; each point that reaches the user needs a name.
describe('takeover review points', () => {
  const table = readFileSync(`${sources}/legacy_points.go`, 'utf8')
  const codes = [...table.matchAll(/^\t"([a-z_]+)":\s+\{\w+, (?!LegacyActionNone)\w+\}/gm)].map(match => match[1])

  it.each([
    ['de', de],
    ['en', en],
    ['fr', fr],
    ['it', it_],
    ['es', es],
  ])('names every point in %s', (_, catalog) => {
    const names = catalog.workshop.review.legacy as Record<string, string>
    expect(codes).toEqual(expect.arrayContaining(['overlap', 'invalid_service_interval']))
    expect(codes.filter(code => !names[code])).toEqual([])
  })
})
