import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { deleteGearDocument, listComponentDocuments, uploadComponentDocument } from '@/api/gear'
import { ModalContainer } from '@/components/Modal'
import { i18n } from '@/i18n/i18n'
import { MAX_DOCUMENT_BYTES } from '@/lib/documentUpload'
import { ModalProvider } from '@/lib/modal'
import { PartDocuments } from './PartDocuments'

vi.mock('@/api/gear', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/gear')>()),
  listComponentDocuments: vi.fn(),
  uploadComponentDocument: vi.fn(),
  deleteGearDocument: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'user' }))

const receipt = {
  id: 'receipt',
  original_filename: 'chain.pdf',
  title: 'Chain receipt',
  content_type: 'application/pdf',
}

function show(readOnly = false) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ModalProvider>
        <PartDocuments partId="part" readOnly={readOnly} />
        <ModalContainer />
      </ModalProvider>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage('en')
  vi.mocked(listComponentDocuments).mockResolvedValue([receipt] as never)
})

it('deletes an attached document only after confirmation', async () => {
  vi.mocked(deleteGearDocument).mockResolvedValue(undefined)
  const user = userEvent.setup()
  show()
  await user.click(await screen.findByRole('button', { name: 'Delete Chain receipt' }))
  expect(deleteGearDocument).not.toHaveBeenCalled()
  expect(screen.getByText(/keep their amount/)).toBeTruthy()
  vi.mocked(listComponentDocuments).mockResolvedValue([])
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  await waitFor(() => expect(screen.queryByText('Chain receipt')).toBeNull())
  expect(vi.mocked(deleteGearDocument).mock.calls[0][0]).toBe('receipt')
})

it('offers no deletion on a past state', async () => {
  show(true)
  expect(await screen.findByText('Chain receipt')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Delete Chain receipt' })).toBeNull()
})

it('says when a photo could not be uploaded', async () => {
  vi.mocked(uploadComponentDocument).mockRejectedValue(new Error('too large'))
  const user = userEvent.setup()
  show()
  await user.upload(screen.getByLabelText('+ Photo'), new File(['x'], 'photo.png', { type: 'image/png' }))
  expect((await screen.findByRole('alert')).textContent).toBe('Upload failed: too large')
})

it('says that a file is too large without sending it', async () => {
  show()
  await screen.findByText('Chain receipt')
  const file = new File(['x'], 'scan.pdf', { type: 'application/pdf' })
  Object.defineProperty(file, 'size', { value: MAX_DOCUMENT_BYTES + 1 })
  await userEvent.setup().upload(screen.getByLabelText('Add document'), file)
  expect(await screen.findByRole('alert')).toHaveTextContent('The file is larger than 30 MB')
  expect(uploadComponentDocument).not.toHaveBeenCalled()
})
