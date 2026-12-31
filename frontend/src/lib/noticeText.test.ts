import { expect, it } from 'vitest'
import { languageName, noticeText } from './noticeText'

it.each([
  ['own language', { de: 'Text', en: 'text' }, { text: 'Text', foreign: null }],
  ['English next', { de: 'Text', en: 'text', fr: 'texte' }, { text: 'text', foreign: 'en' }, 'it'],
  ['then German', { de: 'Text', fr: 'texte' }, { text: 'Text', foreign: 'de' }, 'it'],
  ['then any', { fr: 'texte' }, { text: 'texte', foreign: 'fr' }],
  ['an empty text is none', { de: ' ', fr: 'texte' }, { text: 'texte', foreign: 'fr' }],
  ['no text', {}, null],
])('%s', (_, texts, expected, language = 'de-DE') => {
  expect(noticeText(texts as Record<string, string>, language)).toEqual(expected)
})

it('names a language, and an unusable code as it is', () => {
  expect(languageName('de', 'en')).toBe('German')
  expect(languageName('?', 'en')).toBe('?')
})
