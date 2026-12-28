import { readdirSync, readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import de from '@/i18n/locales/de.json'
import en from '@/i18n/locales/en.json'
import es from '@/i18n/locales/es.json'
import fr from '@/i18n/locales/fr.json'
import it_ from '@/i18n/locales/it.json'
import { bikeIssueCode, bikeIssueChoices, bikeChoiceIssues } from './issueMessages'

// Assembly and replay checks raise these codes as preview issues; each needs
// its own message so a blocked preview names the cause instead of a generic hint.
const sources = '../services/api/internal/workshop'
const patterns = [
  /\bissue\("([A-Za-z_]+)"\)/g,
  /\badd\("([A-Za-z_]+)", (?:true|false)\)/g,
  /\bblockWork\([^)]*"([A-Za-z_]+)"\)/g,
  /AssemblyIssue\{[^}]*Code: "([A-Za-z_]+)"/g,
  /issue\.Code = "([A-Za-z_]+)"/g,
  /\bMounting\w+\s+= "([A-Za-z_]+)"/g,
  /\bCode\w+\s+= "([A-Za-z_]+)"/g,
]

function assemblyCodes() {
  const codes = new Set<string>()
  for (const file of readdirSync(sources)) {
    if (!file.endsWith('.go') || file.endsWith('_test.go')) continue
    const text = readFileSync(`${sources}/${file}`, 'utf8')
    for (const pattern of patterns) for (const match of text.matchAll(pattern)) codes.add(match[1])
  }
  return [...codes].sort()
}

describe('workshop preview issue messages', () => {
  it('finds the assembly codes in the backend sources', () => {
    expect(assemblyCodes()).toEqual(
      expect.arrayContaining(['chooseSlot', 'missingMount', 'mountCovered', 'unmountedFill']),
    )
  })

  it.each([
    ['de', de],
    ['en', en],
    ['fr', fr],
    ['it', it_],
    ['es', es],
  ])('names every assembly issue in %s', (_, catalog) => {
    const messages = catalog.workshop.changes.issues as Record<string, string>
    const bikeMessages = catalog.workshop.bike.issues as Record<string, string>
    const missing = assemblyCodes().filter(code => !(bikeIssueCode(code) ? bikeMessages[code] : messages[code]))
    expect(missing).toEqual([])
  })
})

it('offers only the allowed answers and keeps both sides of a legacy pair distinct', () => {
  expect(bikeChoiceIssues).toContain('bikeConflict')
  expect(bikeIssueChoices('bikeHandlebar', ['transfer', 'stay'])).toEqual(['stay', 'transfer'])
  expect(
    bikeIssueChoices('bikeHandlebar', ['transferLeft:a', 'stay:bad', 'transferRight:b', 'transferLeft:b']),
  ).toEqual(['transferLeft:a', 'transferLeft:b', 'transferRight:b'])
  expect(bikeIssueChoices('bikeUnclear', ['pairRight', 'left', 'pairLeft'])).toEqual(['left', 'pairLeft', 'pairRight'])
  expect(bikeIssueChoices('bikeConflict', ['storeOther'])).toEqual(['storeOther'])
  expect(bikeIssueChoices('bikeConflict')).toEqual([])
  expect(bikeIssueChoices('bikePlace', ['store'])).toEqual([])
  expect(bikeIssueChoices('bikePair', ['correct'])).toEqual([])
})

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
