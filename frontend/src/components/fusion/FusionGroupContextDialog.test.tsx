import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ApiError } from '@/api/client'
import { addGroupMember } from '@/api/recordingGroups'
import FusionGroupContextDialog from './FusionGroupContextDialog'

const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))
vi.mock('@/api/recordingGroups', () => ({
  fetchRecordingGroup: vi.fn().mockResolvedValue({ members: [{}, {}] }),
  addGroupMember: vi.fn(),
}))

function addToGroup(error: ApiError) {
  vi.mocked(addGroupMember).mockRejectedValue(error)
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <FusionGroupContextDialog
          activityIdA="a"
          titleA="Morning ride"
          activityIdB="b"
          titleB="Second leg"
          groupIdA="g"
          groupIdB={null}
          onClose={() => {}}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  fireEvent.click(
    screen.getByRole('button', { name: i18n.t('fusionGroupContext.wholeGroupPlus', { activity: 'Second leg' }) }),
  )
}

describe('FusionGroupContextDialog', () => {
  afterEach(() => vi.clearAllMocks())

  it.each([
    ['multisport_leg', 'multisportLegMessage'],
    [undefined, 'alreadyInOtherGroupMessage'],
  ])('explains a conflict with code %s', async (code, message) => {
    addToGroup(new ApiError(409, '', { status: 409, code }))
    await vi.waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: i18n.t(`fusionGroupContext.toasts.${message}`) }),
      ),
    )
  })
})
