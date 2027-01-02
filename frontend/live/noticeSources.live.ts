// Asks the sources of the notices on the map whether they may still be used
// freely: whether the terms still say what was read, and whether every closed
// trail has a license that was checked for its publisher.
import { expect, it } from 'vitest'
import { SOURCES } from './checkedSources'
import { json, passageOf, wording } from './mapServices'

interface Notice {
  license: { name: string; uri: string } | null
  source_id: number
}

interface Page {
  count: number
  next: string | null
  results: Notice[]
}

const PAGES = SOURCES.flatMap(({ name, terms = [] }) => terms.map(({ page, texts }) => ({ name, page, texts })))

it.for(PAGES)('$name still says on $page what was read', async ({ page, texts }, { expect }) => {
  for (const text of texts) expect(await passageOf(page, text), text).toBe(wording(text))
})

it('has terms for every source', () => {
  for (const { key, terms, same_terms_as } of SOURCES) {
    const own = terms ?? SOURCES.find(source => source.key === same_terms_as)?.terms
    expect(own?.length, key).toBeGreaterThan(0)
  }
})

const { api, licenses, publishers } = SOURCES.find(({ key }) => key === 'digitize_the_planet')!

it('names only publishers and licenses that were checked', { timeout: 300_000 }, async ({ expect }) => {
  const known = new Set(
    publishers.flatMap(publisher =>
      publisher.licenses.map(name => {
        const license = licenses.find(checked => checked.name === name)
        return `publisher ${publisher.id}: ${name} ${license?.uri}`
      }),
    ),
  )
  const found = new Set<string>()
  let read = 0
  for (let page = 1; ; page++) {
    const answer = await json<Page>(`${api}closures-and-notices?fields=license,source_id&page=${page}`)
    for (const { license, source_id } of answer.results) {
      found.add(`publisher ${source_id}: ${license?.name} ${license?.uri}`)
    }
    read += answer.results.length
    if (!answer.next) break
  }
  expect(read).toBeGreaterThan(0)
  expect([...found].filter(pair => !known.has(pair))).toEqual([])
})

/** Datasets that a publisher offers itself in the Swiss catalog, with the terms that were checked. */
const DATASETS = publishers.flatMap(({ datasets = [] }) => datasets)

it.for(DATASETS)('$title has the terms that were read', async ({ title, url, terms: checked }, { expect }) => {
  const id = new URL(url).pathname.split('/').pop()
  const { result } = await json<{ result: { title: { de: string }; resources: { license: string }[] } }>(
    `https://ckan.opendata.swiss/api/3/action/package_show?id=${id}`,
  )
  expect(result.title.de).toBe(title)
  expect(new Set(result.resources.map(({ license }) => license))).toEqual(new Set([checked]))
})
