import { describe, it, expect, vi, beforeEach } from 'vitest'

vi.mock('./client', () => ({
  apiClient: vi.fn(),
}))

import { apiClient } from './client'
import { fetchActivityStreams } from './activities'

const mockApiClient = apiClient as ReturnType<typeof vi.fn>

describe('fetchActivityStreams', () => {
  beforeEach(() => vi.clearAllMocks())

  it('requests the effective streams by default', async () => {
    mockApiClient.mockResolvedValueOnce([])
    await fetchActivityStreams('a1')
    expect(mockApiClient).toHaveBeenCalledWith('/activities/a1/streams')
  })

  it('requests stored values when asked', async () => {
    mockApiClient.mockResolvedValueOnce([])
    await fetchActivityStreams('a1', { values: 'stored' })
    expect(mockApiClient).toHaveBeenCalledWith('/activities/a1/streams?values=stored')
  })
})
