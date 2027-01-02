import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { ImportQueueItem } from '@/api/importQueue'
import { fetchActivities } from '@/api/activities'
import { i18n } from '@/i18n/i18n'
import ImportQueueTab from '../ImportQueueTab'

const mocks = vi.hoisted(() => ({
  fetchImportQueue: vi.fn(),
  assignQueueItem: vi.fn(),
  patchQueueItem: vi.fn(),
  deleteQueueItem: vi.fn(),
  downloadQueueFile: vi.fn(),
  resolveSettledSportConflicts: vi.fn(),
  fetchIgnoredPhotoCount: vi.fn(),
  clearIgnoredPhotos: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

vi.mock('@/api/importQueue', () => ({
  fetchImportQueue: mocks.fetchImportQueue,
  assignQueueItem: mocks.assignQueueItem,
  patchQueueItem: mocks.patchQueueItem,
  deleteQueueItem: mocks.deleteQueueItem,
  resolvePdfQueueItem: vi.fn(),
  downloadQueueFile: mocks.downloadQueueFile,
  resolveSettledSportConflicts: mocks.resolveSettledSportConflicts,
  fetchIgnoredPhotoCount: mocks.fetchIgnoredPhotoCount,
  clearIgnoredPhotos: mocks.clearIgnoredPhotos,
}))

vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(async () => ({ activities: [] })) }))

vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))

vi.mock('react-pdf', () => ({
  pdfjs: { version: '0.0.1-test', GlobalWorkerOptions: { workerSrc: '' } },
  Document: ({ file, children }: { file: Blob; children: ReactNode }) => (
    <div data-testid="pdf-document" data-size={file.size}>
      {children}
    </div>
  ),
  Page: () => <div>page</div>,
}))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: mocks.addToast }) }))

const queueItem = (id: string, item_type: ImportQueueItem['item_type'], fields: Partial<ImportQueueItem> = {}) => ({
  id,
  item_type,
  status: 'pending' as const,
  filename: `${id}.fit`,
  created_at: '2026-05-31T10:00:00Z',
  ...fields,
})

const suggestion = (activity_id: string, activity_title: string, timezone: string) => ({
  activity_id,
  activity_title,
  started_at: '2031-05-04T20:30:00Z',
  timezone,
})

function renderQueue(items: ImportQueueItem[]) {
  mocks.fetchImportQueue.mockResolvedValue(items)
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  render(<ImportQueueTab />, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>{children}</MemoryRouter>
      </QueryClientProvider>
    ),
  })
  return { invalidate, queryClient }
}

describe('ImportQueueTab triage', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    for (const mock of Object.values(mocks)) mock.mockReset()
    mocks.fetchIgnoredPhotoCount.mockResolvedValue(0)
  })

  it('says what to do about an import error instead of offering a retry', async () => {
    renderQueue([queueItem('broken', 'import_error', { metadata: { error: 'parse_failed' } })])

    expect(await screen.findByText(/original file is not stored here/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(mocks.deleteQueueItem).toHaveBeenCalledWith('broken'))
    expect(mocks.patchQueueItem).not.toHaveBeenCalled()
  })

  it('shows a queued PDF before it is filed, without offering to delete it there', async () => {
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: () => 'blob:pdf', revokeObjectURL: () => {} }))
    mocks.downloadQueueFile.mockResolvedValue(new Blob(['%PDF-1.4'], { type: 'application/pdf' }))
    renderQueue([queueItem('receipt', 'pdf_untyped', { filename: 'receipt.pdf', file_size: 2048 })])

    fireEvent.click(await screen.findByRole('button', { name: 'View PDF' }))

    expect(await screen.findByTestId('pdf-document')).toHaveAttribute('data-size', '8')
    expect(mocks.downloadQueueFile).toHaveBeenCalledWith('receipt')
    expect(screen.queryByRole('button', { name: 'Delete' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByTestId('pdf-document')).not.toBeInTheDocument()
  })

  it('says when a queued PDF cannot be loaded', async () => {
    mocks.downloadQueueFile.mockRejectedValue(new Error('gone'))
    renderQueue([queueItem('receipt', 'pdf_untyped')])

    fireEvent.click(await screen.findByRole('button', { name: 'View PDF' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('The document could not be loaded.')
  })

  it('counts a discarded photo and asks about it again on request', async () => {
    renderQueue([queueItem('photo', 'image_no_match')])
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    expect(screen.queryByText(/no longer ask about/)).not.toBeInTheDocument()

    // The photo was the last entry, so the notice belongs to the empty queue.
    mocks.fetchImportQueue.mockResolvedValue([])
    mocks.fetchIgnoredPhotoCount.mockResolvedValue(1)
    expect(await screen.findByText('No open items')).toBeInTheDocument()
    expect(await screen.findByText('Imports no longer ask about 1 photo.')).toBeInTheDocument()

    const askAgain = () => {
      fireEvent.click(screen.getByRole('button', { name: 'Ask again' }))
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Ask again' }))
    }
    fireEvent.click(screen.getByRole('button', { name: 'Ask again' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    expect(mocks.clearIgnoredPhotos).not.toHaveBeenCalled()

    mocks.clearIgnoredPhotos.mockRejectedValueOnce(new Error('offline'))
    askAgain()
    expect(await screen.findByRole('alert')).toBeInTheDocument()

    mocks.fetchIgnoredPhotoCount.mockResolvedValue(0)
    askAgain()
    await waitFor(() => expect(screen.queryByText(/no longer ask about/)).not.toBeInTheDocument())
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
  })

  it.each(['image_ambiguous', 'image_no_match'] as const)('removes a %s answered in another window', async type => {
    vi.mocked(fetchActivities).mockResolvedValue({
      activities: [{ id: 'ride', title: 'Synthetic ride', sport_type: 'cycling', started_at: '2031-05-04T09:00:00Z' }],
    } as never)
    const candidates = [{ activity_id: 'ride', activity_title: 'Synthetic ride', started_at: '2031-05-04T09:00:00Z' }]
    renderQueue([queueItem('photo', type, { metadata: { ambiguous_candidates: candidates } })])
    const choose = async () => {
      if (type === 'image_no_match') fireEvent.focus(await screen.findByRole('textbox'))
      const choice = await screen.findByRole('button', { name: /Synthetic ride/ })
      fireEvent.mouseDown(choice)
      fireEvent.click(choice)
      fireEvent.click(screen.getByRole('button', { name: 'Assign' }))
    }
    mocks.assignQueueItem.mockRejectedValueOnce(new ApiError(500, 'synthetic'))
    await choose()
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()

    mocks.assignQueueItem.mockRejectedValueOnce(new ApiError(409, 'synthetic', { code: 'photo_question_closed' }))
    mocks.fetchImportQueue.mockResolvedValue([])
    fireEvent.click(screen.getByRole('button', { name: 'Assign' }))
    expect(await screen.findByText('No open items')).toBeInTheDocument()
    expect(mocks.assignQueueItem).toHaveBeenLastCalledWith('photo', 'ride')
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'info',
      title: 'This photo has been assigned or discarded in the meantime.',
    })
  })

  it('suggests tours with their local time and always offers the search', async () => {
    vi.mocked(fetchActivities).mockResolvedValue({
      activities: [{ id: 'hike', title: 'Synthetic hike', sport_type: 'hiking', started_at: '2031-05-04T09:00:00Z' }],
    } as never)
    renderQueue([
      queueItem('photo', 'image_ambiguous', {
        metadata: {
          ambiguous_candidates: [suggestion('ride', 'Synthetic ride', 'Asia/Tokyo'), suggestion('run', '', 'UTC')],
        },
      }),
    ])

    const suggestions = await screen.findByRole('group', { name: 'Possible activities:' })
    const ride = within(suggestions).getByRole('button', { name: /^Synthetic ride.*05\/05\/2031, 05:30 AM$/ })
    const run = within(suggestions).getByRole('button', { name: /^Untitled.*05\/04\/2031, 08:30 PM$/ })
    expect(screen.getAllByText('Image - choose an activity')).not.toHaveLength(0)
    expect(screen.getByRole('button', { name: 'Assign' })).toBeDisabled()
    fireEvent.click(run)
    fireEvent.click(ride)
    expect(ride).toHaveAttribute('aria-pressed', 'true')
    expect(run).toHaveAttribute('aria-pressed', 'false')

    const search = screen.getByRole('textbox', { name: 'Search another activity...' })
    fireEvent.focus(search)
    fireEvent.click(await screen.findByRole('button', { name: /Synthetic hike/ }))
    expect(search).toHaveValue('Synthetic hike')
    expect(ride).toHaveAttribute('aria-pressed', 'false')
    expect(screen.queryByRole('button', { name: /Synthetic hike/ })).not.toBeInTheDocument()

    // A suggestion replaces what was found, and the other way round.
    fireEvent.click(ride)
    expect(search).toHaveValue('')
    fireEvent.change(search, { target: { value: 'hike' } })
    fireEvent.click(await screen.findByRole('button', { name: /Synthetic hike/ }))
    mocks.assignQueueItem.mockResolvedValue({})
    fireEvent.click(screen.getByRole('button', { name: 'Assign' }))
    await waitFor(() => expect(mocks.assignQueueItem).toHaveBeenCalledWith('photo', 'hike'))
  })

  it('forgets a chosen suggestion that is gone when the list loads again', async () => {
    const photo = (...suggestions: ReturnType<typeof suggestion>[]) =>
      queueItem('photo', 'image_ambiguous', { metadata: { ambiguous_candidates: suggestions } })
    const ride = suggestion('ride', 'Synthetic ride', 'UTC')
    const run = suggestion('run', 'Synthetic run', 'UTC')
    const { queryClient } = renderQueue([photo(ride, run)])
    fireEvent.click(await screen.findByRole('button', { name: /Synthetic ride/ }))
    const assign = screen.getByRole('button', { name: 'Assign' })
    expect(assign).toBeEnabled()

    mocks.fetchImportQueue.mockResolvedValue([photo(run)])
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(screen.queryByRole('button', { name: /Synthetic ride/ })).not.toBeInTheDocument())
    expect(assign).toBeDisabled()

    mocks.fetchImportQueue.mockResolvedValue([photo(ride, run)])
    await act(() => queryClient.invalidateQueries())
    const restored = await screen.findByRole('button', { name: /Synthetic ride/ })
    expect(restored).toHaveAttribute('aria-pressed', 'false')
    expect(assign).toBeDisabled()

    fireEvent.click(restored)
    expect(restored).toHaveAttribute('aria-pressed', 'true')
    expect(assign).toBeEnabled()

    fireEvent.click(screen.getByRole('button', { name: /Synthetic run/ }))
    mocks.assignQueueItem.mockResolvedValue({})
    fireEvent.click(assign)
    await waitFor(() => expect(mocks.assignQueueItem).toHaveBeenCalledWith('photo', 'run'))
  })

  it.each(['image_ambiguous', 'image_no_match', 'image_no_exif'] as const)(
    'drops the chosen activity of a %s when the user searches on',
    async type => {
      vi.mocked(fetchActivities).mockResolvedValue({
        activities: [{ id: 'hike', title: 'Synthetic hike', sport_type: 'hiking', started_at: '2031-05-04T09:00:00Z' }],
      } as never)
      const ambiguous_candidates = [suggestion('ride', 'Synthetic ride', 'UTC')]
      renderQueue([queueItem('photo', type, { metadata: { ambiguous_candidates } })])
      const search = await screen.findByRole('textbox')
      const assign = screen.getByRole('button', { name: 'Assign' })
      const pick = async () => {
        fireEvent.focus(search)
        fireEvent.click(await screen.findByRole('button', { name: /Synthetic hike/ }))
        expect(search).toHaveValue('Synthetic hike')
        expect(assign).toBeEnabled()
      }
      for (const value of ['Synthetic hi', '']) {
        await pick()
        fireEvent.change(search, { target: { value } })
        expect(search).toHaveValue(value)
        expect(assign).toBeDisabled()
      }
      if (type === 'image_ambiguous') {
        const ride = screen.getByRole('button', { name: /Synthetic ride/ })
        fireEvent.click(ride)
        expect(assign).toBeEnabled()
        fireEvent.change(search, { target: { value: 'hike' } })
        expect(ride).toHaveAttribute('aria-pressed', 'false')
        expect(assign).toBeDisabled()
      }
      expect(mocks.assignQueueItem).not.toHaveBeenCalled()
    },
  )

  it('removes a photo that can no longer be discarded', async () => {
    mocks.deleteQueueItem.mockRejectedValueOnce(new ApiError(500, 'synthetic'))
    renderQueue([queueItem('photo', 'image_no_match')])
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()

    mocks.deleteQueueItem.mockRejectedValueOnce(new ApiError(409, 'synthetic', { code: 'photo_question_closed' }))
    mocks.fetchImportQueue.mockResolvedValue([])
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(await screen.findByText('No open items')).toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'info',
      title: 'This photo has been assigned or discarded in the meantime.',
    })
  })

  it('filters by type and returns to all entries when the last one of a type is done', async () => {
    const image = queueItem('photo', 'image_no_match')
    const error = queueItem('broken', 'import_error')
    const pdf = queueItem('receipt', 'pdf_untyped')
    renderQueue([image, error, pdf])

    const filters = within(await screen.findByRole('group', { name: 'Filter by type' }))
    expect(filters.getAllByRole('button').map(pill => pill.textContent)).toEqual([
      'All3',
      'Images1',
      'PDFs1',
      'Errors1',
    ])
    expect(filters.getByRole('button', { name: /^All/ })).toHaveAttribute('aria-pressed', 'true')
    const errors = filters.getByRole('button', { name: /^Errors/ })
    expect(errors).toHaveAttribute('aria-pressed', 'false')
    fireEvent.click(errors)
    expect(errors).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByText('broken.fit')).toBeInTheDocument()
    expect(screen.queryByText('photo.fit')).not.toBeInTheDocument()

    mocks.fetchImportQueue.mockResolvedValue([image, pdf])
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(await screen.findByText('photo.fit')).toBeInTheDocument()
    expect(screen.getByText('receipt.fit')).toBeInTheDocument()
  })

  it('closes the conflicts without a contradiction after a confirmation', async () => {
    mocks.resolveSettledSportConflicts.mockResolvedValue(2)
    const conflict = (id: string, settled?: boolean) =>
      queueItem(id, 'sport_conflict', {
        settled,
        metadata: { activity_id: id, platform_sport: 'running', file_sport: 'running' },
      })
    const { invalidate } = renderQueue([conflict('one', true), conflict('two', true), conflict('three')])

    expect(await screen.findByText('2 sport conflicts without a contradiction')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Resolve all' }))
    expect(mocks.resolveSettledSportConflicts).not.toHaveBeenCalled()

    mocks.fetchImportQueue.mockResolvedValue([conflict('three')])
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Resolve all' }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 sport conflicts resolved' }),
    )
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity'] })
    await waitFor(() => expect(screen.queryByText(/without a contradiction/)).not.toBeInTheDocument())
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
