import { afterEach, expect, it, vi } from 'vitest'
import { radarTime, radarTimes, readPage } from './images'

const oldKey = ['2030/12/31/OPERA/COMP/OPERA', '20301231T2355', '0', 'DBZH.tiff'].join('@')
const key = ['2031/01/01/OPERA/COMP/OPERA', '20310101T0000', '0', 'DBZH.tiff'].join('@')
const midnight = Date.UTC(2031, 0, 1)

function page(keys: string[], next = '') {
  return new Response(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
    <IsTruncated>${Boolean(next)}</IsTruncated>
    ${keys.map(k => `<Contents><Key>${k}</Key><LastModified>2031-02-02</LastModified></Contents>`).join('')}
    <NextContinuationToken>${next}</NextContinuationToken></ListBucketResult>`)
}
afterEach(() => vi.unstubAllGlobals())

it('accepts only matching UTC paths, products and valid five-minute timestamps', () => {
  expect(radarTime(key)).toEqual({ at: midnight, value: key, precision: 'time' })
  for (const bad of [
    '../' + key,
    key.replace('2031/', '2030/'),
    key.replace('DBZH', 'RATE'),
    key.replace('0000', '0003'),
    key.replace('/01/01/', '/02/30/').replace('0101T', '0230T'),
    key + '?foo',
  ])
    expect(radarTime(bad)).toBeNull()
})

it('uses the latest listed time of the previous day when today is empty', async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(page([]))
    .mockResolvedValueOnce(page([oldKey]))
  vi.stubGlobal('fetch', fetch)
  expect(await radarTimes(new AbortController().signal, true, midnight + 60000)).toEqual([radarTime(oldKey)])
  expect(new URL(fetch.mock.calls[1][0]).searchParams.get('start-after')).toContain('20301231T2331')
})

it('follows continuation tokens, skips missing times and ignores future, old and duplicate keys', async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(page([key, key.replace('0000', '0100')], 'a+b/'))
    .mockResolvedValueOnce(page([key]))
    .mockResolvedValueOnce(page([oldKey, oldKey.replace('2355', '0000')]))
  vi.stubGlobal('fetch', fetch)
  expect(await radarTimes(new AbortController().signal, false, midnight + 60000)).toEqual([
    radarTime(key),
    radarTime(oldKey),
  ])
  expect(new URL(fetch.mock.calls[1][0]).searchParams.get('continuation-token')).toBe('a+b/')
})

it('rejects broken listings instead of treating them as empty', () => {
  expect(() => readPage('<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>')).toThrow()
  expect(() => readPage('<Error/>')).toThrow()
})
