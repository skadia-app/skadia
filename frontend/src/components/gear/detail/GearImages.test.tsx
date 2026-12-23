import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import {
  deleteGearDocument,
  downloadGearDocumentBlob,
  fetchGearDocuments,
  listComponentDocuments,
  uploadComponentDocument,
  uploadGearDocument,
} from '@/api/gear'
import GearDocumentSection from '@/components/GearDocumentSection'
import { PartDocuments } from '@/components/gear/workshop/PartDocuments'
import { ModalContainer } from '@/components/Modal'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { ComponentImagesSection, GearImagesSection } from './GearImages'

vi.mock('@/api/gear', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/gear')>()),
  deleteGearDocument: vi.fn(),
  downloadGearDocumentBlob: vi.fn(),
  downloadGearDocument: vi.fn(async () => Promise.reject(new Error('offline'))),
  fetchGearDocuments: vi.fn(),
  listComponentDocuments: vi.fn(),
  uploadComponentDocument: vi.fn(),
  uploadGearDocument: vi.fn(),
}))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'owner', useAccountCurrency: () => 'EUR' }))

const photo = (id: string, title: string) => ({
  id,
  title,
  original_filename: `${id}.jpg`,
  content_type: 'image/jpeg',
  doc_type: 'photo',
})
const readWorkshop = vi.fn(async () => 'workshop')
/** The lists and headers of the page, which name the photo of their rows. */
function Workshop() {
  useQuery({ queryKey: ['workshop', 'owner', 0], queryFn: readWorkshop, staleTime: 300_000 })
  return null
}
function show(ui: React.ReactElement) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ToastProvider>
        <ModalProvider>
          <Workshop />
          {ui}
          <ModalContainer />
        </ModalProvider>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage('en')
  const photos = [photo('one', 'Front'), photo('two', 'Side')]
  vi.mocked(fetchGearDocuments).mockResolvedValue(photos as never)
  vi.mocked(listComponentDocuments).mockResolvedValue(photos as never)
  vi.mocked(downloadGearDocumentBlob).mockResolvedValue('blob:photo')
  URL.revokeObjectURL = vi.fn()
})

it.each([
  ['equipment', <GearImagesSection key="gear" gearId="bike" />],
  ['a part', <ComponentImagesSection key="part" componentId="saddle" />],
])('opens and leaves the photos of %s with the keyboard', async (_, section) => {
  const user = userEvent.setup()
  show(section)
  const front = await screen.findByRole('button', { name: 'Enlarge photo “Front”' })
  front.focus()
  await user.keyboard('{Enter}')
  const opened = within(screen.getByRole('dialog', { name: 'Front' }))
  expect(opened.getByRole('button', { name: 'Close' })).toHaveFocus()
  await user.tab()
  expect(opened.getByRole('button', { name: 'Next photo' })).toHaveFocus()
  await user.keyboard('{Enter}')
  // The button is gone at the last photo; the keys still work.
  expect(screen.getByRole('dialog', { name: 'Side' })).toHaveFocus()
  expect(screen.getByRole('button', { name: 'Previous photo' })).toBeInTheDocument()
  await user.keyboard('{ArrowLeft}')
  expect(screen.getByRole('dialog', { name: 'Front' })).toBeInTheDocument()
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(front).toHaveFocus()
})

it('reaches the upload of equipment photos with the keyboard', async () => {
  const user = userEvent.setup()
  show(<GearImagesSection gearId="bike" />)
  await screen.findByRole('button', { name: 'Delete photo “Front”' })
  await user.tab()
  expect(screen.getByLabelText('+ Add photo')).toHaveFocus()
  // A hidden field takes no focus in the browser.
  expect(screen.getByLabelText('+ Add photo')).not.toHaveClass('hidden')
})

it('says when a photo could not be deleted', async () => {
  vi.mocked(deleteGearDocument).mockRejectedValue(new Error('offline'))
  const user = userEvent.setup()
  show(<GearImagesSection gearId="bike" />)
  await user.click(await screen.findByRole('button', { name: 'Delete photo “Front”' }))
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('The photo could not be deleted')
})

it('reads the workshop again after a document of equipment was added or deleted', async () => {
  const receipt = { ...photo('receipt', 'Bill'), doc_type: 'receipt', content_type: 'application/pdf' }
  vi.mocked(fetchGearDocuments).mockResolvedValue([receipt] as never)
  vi.mocked(uploadGearDocument).mockResolvedValue(receipt as never)
  vi.mocked(deleteGearDocument).mockResolvedValue(undefined)
  const user = userEvent.setup()
  show(<GearDocumentSection gearId="bike" />)
  await user.click(await screen.findByRole('button', { name: '+ Add document' }))
  const file = document.querySelector<HTMLInputElement>('input[type="file"]')!
  await user.upload(file, new File(['x'], 'bill.pdf', { type: 'application/pdf' }))
  await user.click(screen.getByRole('button', { name: 'Upload' }))
  await waitFor(() => expect(readWorkshop).toHaveBeenCalledTimes(2))
  await user.click(screen.getByRole('button', { name: /Bill/ }))
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  await user.click(screen.getAllByRole('button', { name: 'Delete' }).at(-1)!)
  await waitFor(() => expect(readWorkshop).toHaveBeenCalledTimes(3))
})

it('reads the workshop again after a document of a part was added', async () => {
  vi.mocked(uploadComponentDocument).mockResolvedValue(photo('new', 'New') as never)
  const user = userEvent.setup()
  show(<PartDocuments partId="saddle" readOnly={false} />)
  await user.upload(await screen.findByLabelText('Add document'), new File(['x'], 'bill.pdf'))
  await waitFor(() => expect(readWorkshop).toHaveBeenCalledTimes(2))
})
