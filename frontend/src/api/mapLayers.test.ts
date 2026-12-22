import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiClient } from './client'
import { deleteMapLayer, deleteUserMapLayer, fetchAdminMapLayers, fetchMapLayers } from './mapLayers'

vi.mock('./client', async importOriginal => ({
  ...(await importOriginal<typeof import('./client')>()),
  apiClient: vi.fn(),
}))

describe.each([
  ['fetchMapLayers', fetchMapLayers],
  ['fetchAdminMapLayers', fetchAdminMapLayers],
])('%s', (_name, fetchLayers) => {
  beforeEach(() => vi.mocked(apiClient).mockReset())

  it('marks every layer as provided by the installation, also those not shipped with Skadia', async () => {
    vi.mocked(apiClient).mockResolvedValue({
      layers: [
        { id: 1, is_system: true },
        { id: 2, is_system: false },
      ],
      system_visibility: {},
    })
    const { layers } = await fetchLayers()
    expect(layers.map(layer => layer.scope)).toEqual(['instance', 'instance'])
  })

  it('returns an empty list when there are no layers', async () => {
    vi.mocked(apiClient).mockResolvedValue({ layers: null, system_visibility: {} })
    expect((await fetchLayers()).layers).toEqual([])
  })
})

describe.each([
  ['deleteMapLayer', deleteMapLayer],
  ['deleteUserMapLayer', deleteUserMapLayer],
])('%s', (_name, deleteLayer) => {
  // A returned mock would count as clean-up and be called after the test.
  beforeEach(() => void vi.mocked(apiClient).mockReset())

  it('counts a layer that is already gone as deleted', async () => {
    vi.mocked(apiClient).mockRejectedValue(new ApiError(404, ''))
    await expect(deleteLayer(1)).resolves.toBeUndefined()
  })

  it('reports every other error', async () => {
    vi.mocked(apiClient).mockRejectedValue(new ApiError(500, ''))
    await expect(deleteLayer(1)).rejects.toThrow('500')
  })
})
