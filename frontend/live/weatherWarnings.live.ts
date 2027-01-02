import { createHash } from 'node:crypto'
import { expect, it } from 'vitest'
import { SOURCES } from './checkedSources'
import { WEATHER_LICENSE } from './mapLayerTerms'
import { htmlOf, load, wording } from './mapServices'

const source = SOURCES.find(s => s.key === 'weather_dwd')!

function dataLicense(page: Document) {
  const marker = wording(source.terms![0].texts[0])
  const data = [...page.querySelectorAll('p')].filter(p => wording(p.textContent ?? '').includes(marker))
  if (data.length !== 1) return []
  return [...data[0].querySelectorAll('a')]
    .filter(a => wording(a.textContent ?? '') === wording(source.licenses[0].name))
    .map(a => a.getAttribute('href'))
}

it('does not accept an unrelated license link for the warning areas', () => {
  const page = new DOMParser().parseFromString(
    `<p><a href="${source.licenses[0].uri}">CC BY 4.0</a></p>
    <p><a href="/changed">CC BY 4.0</a>${source.terms![0].texts[0]}</p>`,
    'text/html',
  )
  expect(dataLicense(page)).toEqual(['/changed'])
})

// weatherMaps.live.ts checks both full legal passages, including additions
// between the first and last words. Also check the license they link to.
it('still links the German warnings to the checked license', async () => {
  expect(source.type).toBe('weather')
  expect(source.documents).toHaveLength(5)
  expect(source.licenses).toEqual([
    { name: 'CC BY 4.0', uri: 'https://creativecommons.org/licenses/by/4.0/', attribution: true },
  ])
  const page = await htmlOf(WEATHER_LICENSE[0].page)
  expect(dataLicense(page)).toEqual([source.licenses[0].uri])
})

// The access rules, CAP profile and notes, product list including geometry
// and the attribution of the combined areas are published as whole files.
it.for(source.documents!)('still supplies the reviewed document at $url', async ({ url, sha256 }) => {
  const response = await load(url)
  expect(response.ok).toBe(true)
  expect(
    createHash('sha256')
      .update(await response.bytes())
      .digest('hex'),
  ).toBe(sha256)
})

it('links the warning profile, implementation notes and product list from the current help page', async () => {
  const help = 'https://www.dwd.de/opendatahelp'
  const page = await htmlOf(help)
  const links = [...page.querySelectorAll('a[href]')].map(a => {
    const link = new URL(a.getAttribute('href')!, help)
    link.pathname = link.pathname.replace(/;jsessionid=[^/;]+$/, '')
    return link.href
  })
  const documents = source.documents!.filter(d => new URL(d.url).origin === new URL(help).origin)
  expect(documents).toHaveLength(3)
  for (const { url } of documents) expect(links).toContain(url)
})
