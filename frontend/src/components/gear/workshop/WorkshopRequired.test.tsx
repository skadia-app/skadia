import { QueryClient, QueryClientProvider, useMutation } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { useWorkshopRequired, WorkshopRequiredNotice } from './WorkshopRequired'

vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'owner' }))

const preview = { code: 'workshop_preview_required', status: 409 }

function Page({ enabled, status, body }: { enabled: boolean; status: number; body: Record<string, unknown> }) {
  const required = useWorkshopRequired(enabled)
  const location = useLocation()
  const write = useMutation({ mutationFn: () => Promise.reject(new ApiError(status, '{}', body)) })
  return (
    <>
      <button type="button" onClick={() => write.mutate()}>
        write
      </button>
      {required.required && (
        <WorkshopRequiredNotice
          problem={required.problem}
          onOpen={required.open}
          onReload={required.reload}
          onDismiss={required.dismiss}
        />
      )}
      <output data-testid="location">{location.pathname + location.search}</output>
    </>
  )
}

function show(enabled = true, body: Record<string, unknown> = preview, status = 409) {
  const client = new QueryClient()
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  render(
    <MemoryRouter initialEntries={['/gear/legacy']}>
      <QueryClientProvider client={client}>
        <Page enabled={enabled} status={status} body={body} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return { invalidate }
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('useWorkshopRequired', () => {
  it('reports a write the workshop now records and reloads the workshop data on request', async () => {
    const { invalidate } = show()
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('The change was not saved')
    fireEvent.click(screen.getByRole('button', { name: 'Open in the workshop' }))
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['workshop', 'owner', expect.any(Number)] })
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('can be dismissed and stays silent while disabled', async () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('ignores writes while the page already shows the workshop', async () => {
    show(false)
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
  })

  it('opens the workshop at the part a refused write addressed and names the reason', async () => {
    const part = '0b9c7a4e-1f2d-4c3b-9a8e-7d6c5b4a3f21'
    show(true, { ...preview, reason: 'mount', instance: `/api/v1/gear/components/${part}` })
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('needs a position or assembly')
    fireEvent.click(screen.getByRole('button', { name: 'Open in the workshop' }))
    expect(screen.getByTestId('location')).toHaveTextContent(`/gear?tab=inventory&component=${part}`)
  })

  it('asks to retry a busy write and to reload after a concurrent change', async () => {
    show(true, { code: 'workshop_busy' })
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('try again in a moment')
    expect(screen.queryByRole('button', { name: 'Open in the workshop' })).toBeNull()
  })

  it('reloads the details after the equipment changed while saving', async () => {
    const { invalidate } = show(true, { code: 'workshop_changed' })
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('has changed in the meantime')
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['gear-detail'] })
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('explains a change the workshop cannot record, including the step limit', async () => {
    show(true, { code: 'workshop_invalid', reason: 'too_many_changes' }, 422)
    fireEvent.click(screen.getByRole('button', { name: 'write' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('at most 500')
  })
})
