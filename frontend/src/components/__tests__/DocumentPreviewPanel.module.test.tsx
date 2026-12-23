import '@testing-library/jest-dom/vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import DocumentPreviewPanel from '../DocumentPreviewPanel'

const viewer = vi.hoisted(() => {
  let fail = () => {}
  const gate = new Promise<void>((_, reject) => {
    fail = () => reject(new Error('chunk is gone'))
  })
  return { gate, fail: () => fail() }
})

vi.mock('react-pdf', async () => {
  await viewer.gate
  return {}
})

vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))

describe('DocumentPreviewPanel', () => {
  beforeEach(() => i18n.changeLanguage('en'))

  it('waits for the PDF viewer and says when it cannot be loaded', async () => {
    URL.createObjectURL = () => 'blob:pdf'
    URL.revokeObjectURL = () => {}
    const load = vi.fn(async () => new Blob(['%PDF-1.4'], { type: 'application/pdf' }))
    render(
      <DocumentPreviewPanel
        documentId="document-1"
        contentType="application/pdf"
        filename="synthetic.pdf"
        load={load}
        onClose={vi.fn()}
      />,
    )

    // The file is there, the viewer is not.
    await waitFor(() => expect(screen.getAllByRole('button', { name: 'Download' })[0]).toBeEnabled())
    expect(screen.getByRole('img', { name: 'Loading...' })).toBeInTheDocument()
    expect(screen.queryByText('application/pdf')).not.toBeInTheDocument()

    viewer.fail()
    expect(await screen.findByRole('alert')).toHaveTextContent(/PDF viewer could not be loaded/)
    expect(screen.queryByRole('img', { name: 'Loading...' })).not.toBeInTheDocument()
  })
})
