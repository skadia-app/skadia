import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ImportQueueItem } from '@/api/importQueue'
import { i18n } from '@/i18n/i18n'
import ImportQueueTab from '../ImportQueueTab'

const mocks = vi.hoisted(() => ({
  fetchImportQueue: vi.fn(),
  patchQueueItem: vi.fn(),
  deleteQueueItem: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

vi.mock('@/api/importQueue', () => ({
  fetchImportQueue: mocks.fetchImportQueue,
  assignQueueItem: vi.fn(),
  patchQueueItem: mocks.patchQueueItem,
  deleteQueueItem: mocks.deleteQueueItem,
  resolvePdfQueueItem: vi.fn(),
}))

vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

const queueItem = (id: string, item_type: ImportQueueItem['item_type'], fields: Partial<ImportQueueItem> = {}) => ({
  id,
  item_type,
  status: 'pending' as const,
  filename: `${id}.fit`,
  created_at: '2026-05-31T10:00:00Z',
  ...fields,
})

function renderQueue(items: ImportQueueItem[]) {
  mocks.fetchImportQueue.mockResolvedValue(items)
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<ImportQueueTab />, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>{children}</MemoryRouter>
      </QueryClientProvider>
    ),
  })
}

describe('ImportQueueTab triage', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    for (const mock of Object.values(mocks)) mock.mockReset()
  })

  it('says what to do about an import error instead of offering a retry', async () => {
    renderQueue([queueItem('broken', 'import_error', { metadata: { error: 'parse_failed' } })])

    expect(await screen.findByText(/original file is not stored here/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(mocks.deleteQueueItem).toHaveBeenCalledWith('broken'))
    expect(mocks.patchQueueItem).not.toHaveBeenCalled()
  })
})
