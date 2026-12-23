import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { uploadGearDocument } from '@/api/gear'
import { useWorkshop } from '@/api/workshop'
import { PostingEditor } from './PostingEditor'

vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useAccountCurrency: () => 'EUR',
}))
const api = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: api,
}))
vi.mock('@/api/gear', () => ({
  fetchGearDocuments: vi.fn(async () => []),
  listComponentDocuments: vi.fn(async () => []),
  uploadGearDocument: vi.fn(),
  uploadComponentDocument: vi.fn(),
}))

const target = { kind: 'gear', id: 'bike' }

function Page({ onReview }: { onReview: (revision?: string) => void }) {
  const view = useWorkshop({ view: 'costs', gear: 'bike' })
  if (!view.data) return null
  return (
    <PostingEditor
      rows={[{ target, name: 'Pendlerfahrrad' }]}
      costs={view.data.costs}
      zone="Europe/Berlin"
      query={{ gear: 'bike' }}
      onReview={() => onReview(view.data?.revision)}
      onClose={vi.fn()}
    />
  )
}

it('starts the review of a booking from the state its uploaded receipt created', async () => {
  let revision = 1
  const reads: (() => void)[] = []
  api.mockImplementation(
    () =>
      new Promise(resolve => {
        const answer = () => resolve({ revision: String(revision), costs: { postings: [], receipts: [] } })
        if (revision === 1) answer()
        else reads.push(answer)
      }),
  )
  vi.mocked(uploadGearDocument).mockImplementation(async () => {
    revision = 2
    return { id: 'bill', original_filename: 'beleg.pdf' } as never
  })
  const onReview = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Page onReview={onReview} />
    </QueryClientProvider>,
  )
  fireEvent.change(await screen.findByRole('textbox', { name: /^Betrag/ }), { target: { value: '32' } })
  fireEvent.change(screen.getByLabelText('Beleg hochladen'), { target: { files: [new File(['x'], 'beleg.pdf')] } })
  await waitFor(() => expect(reads).toHaveLength(1))
  const review = screen.getByRole('button', { name: 'Änderungen prüfen' })
  expect(review).toBeDisabled()
  reads.forEach(answer => answer())
  await waitFor(() => expect(review).toBeEnabled())
  expect(screen.getByRole('checkbox', { name: 'beleg.pdf' })).toBeChecked()
  fireEvent.click(review)
  expect(onReview).toHaveBeenCalledWith('2')
})

it('lists the receipts by name', async () => {
  const receipts = ['beleg 10.pdf', 'Zubehör.pdf', 'beleg 9.pdf'].map((title, i) => ({ id: `r${i}`, title }))
  api.mockResolvedValue({ revision: '1', costs: { postings: [], receipts } })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Page onReview={vi.fn()} />
    </QueryClientProvider>,
  )
  await screen.findByRole('checkbox', { name: 'Zubehör.pdf' })
  const names = screen.getAllByRole('checkbox', { name: /pdf$/ }).map(box => box.closest('label')?.textContent)
  expect(names).toEqual(['beleg 9.pdf', 'beleg 10.pdf', 'Zubehör.pdf'])
})
