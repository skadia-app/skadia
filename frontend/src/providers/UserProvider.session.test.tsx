import { useState } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAccountMapViewport } from '@/hooks/useAccountMapViewport'
import { resetAuthSession } from '@/lib/authSession'
import { loadViewport, type StoredViewport } from '@/lib/mapViewport'
import { queryClient } from '@/lib/queryClient'
import { UserProvider, useUser } from './UserProvider'

const mocks = vi.hoisted(() => ({ me: vi.fn(), viewport: vi.fn() }))
vi.mock('@/api/auth', () => ({ getMe: mocks.me, updateMe: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: mocks.viewport }))
vi.mock('@/i18n/i18n', () => ({ i18n: { language: 'en' }, setLanguagePreference: vi.fn() }))

const first = { user_id: 'one', locale: 'en', units: 'metric' }
const second = { ...first, user_id: 'two' }
const firstCamera: StoredViewport = { center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' }
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => {
    resolve = done
  })
  return { promise, resolve }
}
function Camera() {
  const [camera] = useState(loadViewport)
  return (
    <>
      <output data-testid="camera">{JSON.stringify(camera)}</output>
      <img alt="Camera preview" src="data:image/png;base64,AA==" />
    </>
  )
}
function CameraRoute() {
  const { user } = useUser()
  const ready = useAccountMapViewport(user?.user_id)
  return ready ? <Camera /> : null
}
function mount(child: React.ReactNode) {
  render(
    <QueryClientProvider client={queryClient}>
      <UserProvider>{child}</UserProvider>
    </QueryClientProvider>,
  )
}

describe('reactive authenticated account pages', () => {
  beforeEach(() => {
    resetAuthSession()
    mocks.me.mockReset()
    mocks.viewport.mockReset()
  })
  afterEach(() => {
    cleanup()
    resetAuthSession()
  })

  it('does not load or wait for a camera preference on unrelated routes', async () => {
    mocks.me.mockResolvedValue(first)
    mount(<span>Account settings</span>)
    expect(await screen.findByText('Account settings')).toBeVisible()
    expect(mocks.viewport).not.toHaveBeenCalled()
  })

  it('removes old camera and preview on an auth reset without an external rerender, then reads the new profile first', async () => {
    mocks.me.mockResolvedValueOnce(first)
    mocks.viewport.mockResolvedValueOnce(firstCamera)
    mount(<CameraRoute />)
    expect(await screen.findByTestId('camera')).toHaveTextContent(JSON.stringify(firstCamera))
    expect(screen.getByAltText('Camera preview')).toBeVisible()
    const nextProfile = deferred<typeof second>()
    mocks.me.mockReturnValueOnce(nextProfile.promise)
    act(() => resetAuthSession())
    expect(screen.queryByTestId('camera')).not.toBeInTheDocument()
    expect(screen.queryByAltText('Camera preview')).not.toBeInTheDocument()
    await waitFor(() => expect(mocks.me).toHaveBeenCalledTimes(2))
    expect(mocks.viewport).toHaveBeenCalledTimes(1)
    const nextCamera = { ...firstCamera, center: [-20, 40] }
    mocks.viewport.mockResolvedValueOnce(nextCamera)
    await act(async () => nextProfile.resolve(second))
    expect(await screen.findByTestId('camera')).toHaveTextContent(JSON.stringify(nextCamera))
    expect(mocks.viewport).toHaveBeenCalledTimes(2)
  })
})
