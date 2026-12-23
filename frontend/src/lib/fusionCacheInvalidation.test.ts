import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { invalidateAfterFusion } from './fusionCacheInvalidation'

it('reads equipment and its usage again', () => {
  const client = new QueryClient()
  const keys = [
    ['gear', 'g1'],
    ['gear-list'],
    ['gear-detail', 'g1'],
    ['gear-costs', 'g1'],
    ['chain-rotation', 'g1'],
    ['maintenance-alerts'],
    ['workshop', 'account', 'inventory'],
  ]
  for (const key of [...keys, ['settings']]) client.setQueryData(key, {})
  invalidateAfterFusion(client, { activityIds: ['a1'] })
  for (const key of keys) expect(client.getQueryState(key)?.isInvalidated, key[0]).toBe(true)
  expect(client.getQueryState(['settings'])?.isInvalidated).toBe(false)
})
