import { StrictMode, useEffect, useState } from 'react'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetAuthSession } from '@/lib/authSession'
import { createViewportWriter, loadViewport, type StoredViewport } from '@/lib/mapViewport'
import { useAccountMapViewport } from './useAccountMapViewport'

const api = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/lib/queryClient', () => ({ clearQueryClientCache: vi.fn() }))

const first: StoredViewport = { center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' }
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => {
    resolve = done
  })
  return { promise, resolve }
}
function Camera({ disposed }: { disposed: () => void }) {
  const [camera] = useState(loadViewport)
  useEffect(() => disposed, [disposed])
  return <output data-testid="camera">{JSON.stringify(camera)}</output>
}
function Account({ id, disposed }: { id: string; disposed: () => void }) {
  const ready = useAccountMapViewport(id)
  return ready ? <Camera disposed={disposed} /> : <span>Loading account</span>
}

describe('account map viewport hydration', () => {
  beforeEach(() => {
    resetAuthSession()
    api.mockReset()
  })
  afterEach(() => {
    cleanup()
    resetAuthSession()
  })

  it('mounts the camera only after its account snapshot arrives', async () => {
    const response = deferred<StoredViewport>()
    api.mockReturnValue(response.promise)
    render(<Account id="one" disposed={vi.fn()} />)
    expect(screen.queryByTestId('camera')).not.toBeInTheDocument()
    await act(async () => response.resolve(first))
    expect(await screen.findByTestId('camera')).toHaveTextContent(JSON.stringify(first))
  })

  it('unmounts old camera/preview state while switching accounts and ignores the disposed writer', async () => {
    api.mockResolvedValueOnce(first)
    const disposed = vi.fn()
    const { rerender } = render(<Account id="one" disposed={disposed} />)
    await screen.findByTestId('camera')
    const oldWriter = createViewportWriter()
    const next = deferred<StoredViewport>()
    api.mockReturnValueOnce(next.promise)
    act(() => {
      resetAuthSession()
      rerender(<Account id="two" disposed={disposed} />)
    })
    expect(disposed).toHaveBeenCalledTimes(1)
    expect(screen.queryByTestId('camera')).not.toBeInTheDocument()
    oldWriter(first)
    const second: StoredViewport = { ...first, center: [-20, 40], viewMode: 'off', baseStyle: 'personal:two' }
    await act(async () => next.resolve(second))
    expect(await screen.findByTestId('camera')).toHaveTextContent(JSON.stringify(second))
    expect(loadViewport()).toEqual(second)
  })

  it('restarts hydration for a new authentication session of the same account', async () => {
    api.mockResolvedValueOnce(first)
    const disposed = vi.fn()
    render(<Account id="one" disposed={disposed} />)
    await screen.findByTestId('camera')
    api.mockResolvedValueOnce(null)
    act(() => resetAuthSession())
    await waitFor(() => expect(screen.getByTestId('camera')).toHaveTextContent('null'))
    expect(disposed).toHaveBeenCalledTimes(1)
  })

  it('does not strand the loading gate under StrictMode effect replay', async () => {
    api.mockResolvedValue(first)
    render(
      <StrictMode>
        <Account id="one" disposed={vi.fn()} />
      </StrictMode>,
    )
    expect(await screen.findByTestId('camera')).toHaveTextContent(JSON.stringify(first))
  })

  it('mounts a default camera if the preference endpoint is unavailable', async () => {
    api.mockRejectedValue(new TypeError('offline'))
    render(<Account id="one" disposed={vi.fn()} />)
    expect(await screen.findByTestId('camera')).toHaveTextContent('null')
  })
})
