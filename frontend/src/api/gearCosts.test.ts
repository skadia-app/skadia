import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from './client'
import { getGearCosts } from './gear'

vi.mock('./client', async importOriginal => ({
  ...(await importOriginal<typeof import('./client')>()),
  apiClient: vi.fn(),
}))

beforeEach(() => vi.mocked(apiClient).mockReset())

it('reports several currencies as a result, other failures as errors', async () => {
  vi.mocked(apiClient).mockRejectedValueOnce(new ApiError(409, '', { error: 'workshop_mixed_currencies' }))
  await expect(getGearCosts('bike')).resolves.toBe('mixedCurrencies')
  vi.mocked(apiClient).mockRejectedValueOnce(new ApiError(500, '', { error: 'internal' }))
  await expect(getGearCosts('bike')).rejects.toBeInstanceOf(ApiError)
})
