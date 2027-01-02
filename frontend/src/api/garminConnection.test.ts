import { beforeEach, describe, expect, it, vi } from 'vitest'
import { compareGarmin, fetchFromGarmin, fetchGarminState } from './garminConnection'

const client = vi.hoisted(() => vi.fn())
vi.mock('./client', () => ({ apiClient: client }))

beforeEach(() => client.mockReset())

describe('a server that does not name health values', () => {
  it.each([
    ['state', async () => (await fetchGarminState()).connection],
    ['action', fetchFromGarmin],
    ['comparison', async () => (await compareGarmin()).connection],
  ])('gives an empty list in the answer to a %s', async (_, ask) => {
    client.mockResolvedValue({ connection: { id: 'c1' } })
    expect(await ask()).toEqual({ id: 'c1', health: [] })
  })

  it('still tells that there is no connection', async () => {
    client.mockResolvedValue({ connection: null })
    expect(await fetchGarminState()).toEqual({ connection: null, failures: [] })
  })
})
