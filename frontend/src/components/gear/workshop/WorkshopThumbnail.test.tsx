import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor } from '@testing-library/react'
import type { ReactElement } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { downloadGearDocument } from '@/api/gear'
import type { WorkshopRow } from '@/api/workshop'
import { workshopImage, WorkshopThumbnail } from './WorkshopThumbnail'

const user = vi.hoisted(() => ({ id: 'owner-a' }))
vi.mock('@/api/gear', () => ({ downloadGearDocument: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => user.id }))

let observed: ((entries: { isIntersecting: boolean }[]) => void)[] = []
class FakeObserver {
  constructor(callback: (entries: { isIntersecting: boolean }[]) => void) {
    observed.push(callback)
  }
  observe() {}
  disconnect() {}
}

function show(tree: ReactElement, client = new QueryClient()) {
  const result = render(<QueryClientProvider client={client}>{tree}</QueryClientProvider>)
  return {
    ...result,
    client,
    again: (next: ReactElement) => result.rerender(<QueryClientProvider client={client}>{next}</QueryClientProvider>),
  }
}

beforeEach(() => {
  user.id = 'owner-a'
  observed = []
  vi.mocked(downloadGearDocument).mockResolvedValue(new Blob(['x'], { type: 'image/jpeg' }))
  URL.createObjectURL = vi.fn(() => 'blob:thumbnail')
  URL.revokeObjectURL = vi.fn()
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

describe('WorkshopThumbnail', () => {
  it('loads the photo only once it scrolls into view and names it', async () => {
    vi.stubGlobal('IntersectionObserver', FakeObserver)
    show(<WorkshopThumbnail documentId="photo-1" alt="Spare tyre" />)
    expect(downloadGearDocument).not.toHaveBeenCalled()
    act(() => observed[0]([{ isIntersecting: true }]))
    expect(await screen.findByRole('img', { name: 'Spare tyre' })).toHaveAttribute('src', 'blob:thumbnail')
    expect(screen.getByRole('img')).toHaveAttribute('loading', 'lazy')
    expect(downloadGearDocument).toHaveBeenCalledExactlyOnceWith('photo-1', 'thumb')
  })

  it('releases a photo a few minutes after no row shows it', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      // The application keeps other reads for a day.
      const client = new QueryClient({ defaultOptions: { queries: { gcTime: 24 * 60 * 60_000 } } })
      const page = show(<WorkshopThumbnail documentId="photo-1" alt="Spare tyre" />, client)
      await screen.findByRole('img')
      page.unmount()
      const cached = () => page.client.getQueryCache().findAll({ queryKey: ['gear-document-image'] })
      expect(cached()).toHaveLength(1)
      await act(async () => {
        vi.advanceTimersByTime(5 * 60_000 + 1)
      })
      expect(cached()).toHaveLength(0)
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps photos apart per account', async () => {
    const page = show(<WorkshopThumbnail documentId="photo-1" alt="Spare tyre" />)
    await screen.findByRole('img')
    user.id = 'owner-b'
    vi.mocked(downloadGearDocument).mockReturnValue(new Promise(() => {}))
    page.again(<WorkshopThumbnail documentId="photo-1" alt="Spare tyre" />)
    await waitFor(() => expect(screen.queryByRole('img')).not.toBeInTheDocument())
    expect(downloadGearDocument).toHaveBeenCalledTimes(2)
  })

  it('omits the thumbnail for rows without a photo', () => {
    const row = { name: 'Chain', target: { kind: 'part', id: 'chain' } } as WorkshopRow
    expect(workshopImage(row)).toBeUndefined()
    expect(workshopImage({ ...row, photoDocumentId: 'photo-2' })?.props).toMatchObject({
      documentId: 'photo-2',
      alt: 'Chain',
    })
  })
})
