import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import DeleteConfirmModal from './DeleteConfirmModal'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function renderDeletion(response: object, ids = ['activity-a', 'activity-b']) {
  const fetch = vi.fn().mockResolvedValue(new Response(JSON.stringify(response), { status: 200 }))
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  client.setQueryData(['activity', ids[0]], { id: ids[0] })
  client.setQueryData(['activity', 'other-recording'], { id: 'other-recording' })
  client.setQueryData(['lifetime-stats', 'x'], {})
  const onDeleted = vi.fn()
  function Harness() {
    const [open, setOpen] = useState(true)
    return (
      <QueryClientProvider client={client}>
        <ToastProvider>
          {open && <DeleteConfirmModal activityIds={ids} onClose={() => setOpen(false)} onDeleted={onDeleted} />}
          <ToastContainer />
        </ToastProvider>
      </QueryClientProvider>
    )
  }
  render(<Harness />)
  return { client, fetch, onDeleted }
}

describe('DeleteConfirmModal', () => {
  it('keeps the cleanup warning visible after a committed bulk deletion closes the dialog', async () => {
    const { client, fetch, onDeleted } = renderDeletion({ deleted: 2, cleanup_pending: true })
    await userEvent.click(screen.getByRole('button', { name: '2 Aktivitäten löschen' }))
    await waitFor(() => expect(onDeleted).toHaveBeenCalledOnce())
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Die Aktivitäten wurden gelöscht. Einige zugehörige Dateien konnten nicht entfernt werden. Bitte wende dich an die Administration.',
    )
    expect(client.getQueryData(['activity', 'activity-a'])).toBeUndefined()
    expect(fetch).toHaveBeenCalledOnce()
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/activities')
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ ids: ['activity-a', 'activity-b'] })
    await userEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('does not warn when bulk file cleanup completed and reads the statistics again', async () => {
    const { client, onDeleted } = renderDeletion({ deleted: 2 })
    await userEvent.click(screen.getByRole('button', { name: '2 Aktivitäten löschen' }))
    await waitFor(() => expect(onDeleted).toHaveBeenCalledOnce())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(client.getQueryState(['lifetime-stats', 'x'])?.isInvalidated).toBe(true)
    // It may show tags of the deleted activities.
    expect(client.getQueryState(['activity', 'other-recording'])?.isInvalidated).toBe(true)
  })

  it('keeps single deletion successful without a bulk response', async () => {
    const { onDeleted, fetch } = renderDeletion({ deleted: true }, ['activity-a'])
    await userEvent.click(screen.getByRole('button', { name: 'diese Aktivität löschen' }))
    await waitFor(() => expect(onDeleted).toHaveBeenCalledOnce())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/activities/activity-a')
  })
})
