import '@testing-library/jest-dom/vitest'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { failLater, settle } from '@/test/intersectionObserver'
import PhotoGalleryPage from './PhotoGalleryPage'

const mocks = vi.hoisted(() => ({
  capabilities: {
    features: {
      photo_embeddings: { configured: false, available: false, reason: 'core_profile' },
    },
  } as Record<string, unknown>,
  listPhotoFeed: vi.fn(),
  searchPhotos: vi.fn(),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: mocks.capabilities }),
}))

vi.mock('@/api/photos', async () => {
  const actual = await vi.importActual<typeof import('@/api/photos')>('@/api/photos')
  return {
    ...actual,
    listPhotoFeed: mocks.listPhotoFeed,
    searchPhotos: mocks.searchPhotos,
  }
})

vi.mock('@/components/ActivityMiniCard', () => ({
  default: () => <div data-testid="activity-mini-card" />,
}))

vi.mock('@/components/AuthenticatedImage', () => ({
  default: ({ src, alt, className }: { src?: string; alt?: string; className?: string }) => (
    <img src={src} alt={alt} className={className} />
  ),
}))

vi.mock('@/components/AuthenticatedMedia', () => ({
  default: () => <div data-testid="authenticated-media" />,
}))

function renderGallery() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <PhotoGalleryPage />
    </QueryClientProvider>,
  )
  return client
}

describe('PhotoGalleryPage deployment capabilities', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.capabilities = {
      features: {
        photo_embeddings: { configured: false, available: false, reason: 'core_profile' },
      },
    }
    mocks.listPhotoFeed.mockResolvedValue({ groups: [], next_page: null })
    mocks.searchPhotos.mockResolvedValue([])
  })

  it('keeps the normal gallery feed visible while hiding semantic photo search in Core', async () => {
    renderGallery()

    expect(screen.queryByPlaceholderText(/Fotos durchsuchen/i)).not.toBeInTheDocument()
    expect(await screen.findByText('Noch keine Fotos vorhanden')).toBeInTheDocument()
    expect(mocks.listPhotoFeed).toHaveBeenCalled()
    expect(mocks.searchPhotos).not.toHaveBeenCalled()
  })

  it('shows semantic search when photo embeddings are available', async () => {
    mocks.capabilities = {
      features: {
        photo_embeddings: { configured: true, available: true },
      },
    }

    renderGallery()

    expect(await screen.findByPlaceholderText(/Fotos durchsuchen/i)).toBeInTheDocument()
  })
})

describe('PhotoGalleryPage load failures', () => {
  const photo = (id: string) => ({ id, original_filename: `${id}.jpg`, content_type: 'image/jpeg' })
  const feedPage = (page: number) => ({
    groups: [{ group_key: `2026-05-1${page}`, group_type: 'day', photos: [photo(`example-${page}`)] }],
    next_page: page < 2 ? page + 1 : null,
  })
  const answerFeed = () => mocks.listPhotoFeed.mockImplementation(async (_sort: string, page: number) => feedPage(page))
  const click = (key: string) => fireEvent.click(screen.getByRole('button', { name: i18n.t(key) }))

  beforeEach(() => {
    vi.clearAllMocks()
    mocks.capabilities = { features: { photo_embeddings: { configured: true, available: true } } }
    answerFeed()
  })
  afterEach(() => {
    // Being online again would read the list once more.
    cleanup()
    onlineManager.setOnline(true)
  })

  const search = () =>
    fireEvent.change(screen.getByPlaceholderText(i18n.t('photoGallery.searchPlaceholder')), {
      target: { value: 'lake' },
    })
  const noResults = () => screen.queryByText(i18n.t('photoGallery.noSearchResults', { query: 'lake' }))

  it('reports a failed first load instead of an empty gallery and loads after a retry', async () => {
    mocks.listPhotoFeed.mockImplementation(failLater)
    renderGallery()
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent(i18n.t('photoGallery.loadError'))
    expect(screen.queryByText(i18n.t('photoGallery.emptyTitle'))).not.toBeInTheDocument()

    answerFeed()
    click('common.retry')
    await settle()
    expect(screen.getByAltText('example-1.jpg')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('keeps the photos when the next page or a refresh fails and loads on after a retry', async () => {
    const client = renderGallery()
    await settle()
    mocks.listPhotoFeed.mockImplementation(failLater)
    click('photoGallery.loadMore')
    await settle()
    expect(screen.getByAltText('example-1.jpg')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(mocks.listPhotoFeed).toHaveBeenCalledTimes(2)

    answerFeed()
    click('common.retry')
    await settle()
    expect(screen.getByAltText('example-2.jpg')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    mocks.listPhotoFeed.mockImplementation(failLater)
    await act(() => client.invalidateQueries({ queryKey: ['photo-feed'] }))
    await settle()
    expect(screen.getByAltText('example-2.jpg')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toBeInTheDocument()
  })

  it('reports a failed search instead of no results', async () => {
    mocks.searchPhotos.mockImplementation(failLater)
    renderGallery()
    search()
    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('photoGallery.loadError'))
    expect(noResults()).not.toBeInTheDocument()

    mocks.searchPhotos.mockResolvedValue([{ photo: photo('example-lake') }])
    click('common.retry')
    expect(await screen.findByAltText('example-lake.jpg')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('does not say that nothing was found while an empty search is tried again', async () => {
    mocks.searchPhotos.mockResolvedValue([])
    const client = renderGallery()
    search()
    await waitFor(() => expect(noResults()).toBeInTheDocument())

    mocks.searchPhotos.mockImplementation(failLater)
    await act(() => client.invalidateQueries({ queryKey: ['photo-search'] }))
    await settle()
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(noResults()).not.toBeInTheDocument()

    let finish = (_: unknown[]) => {}
    mocks.searchPhotos.mockImplementation(
      () =>
        new Promise(resolve => {
          finish = resolve
        }),
    )
    click('common.retry')
    await settle()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(noResults()).not.toBeInTheDocument()

    finish([])
    await settle()
    expect(noResults()).toBeInTheDocument()
  })

  it('reports a missing connection in the gallery and in the search', async () => {
    onlineManager.setOnline(false)
    mocks.listPhotoFeed.mockImplementation(failLater)
    mocks.searchPhotos.mockImplementation(failLater)
    renderGallery()
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(mocks.searchPhotos).not.toHaveBeenCalled()

    search()
    await waitFor(() => expect(mocks.searchPhotos).toHaveBeenCalled())
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(noResults()).not.toBeInTheDocument()
  })
})
