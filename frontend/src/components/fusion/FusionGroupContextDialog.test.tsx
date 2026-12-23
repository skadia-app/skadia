import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, useLocation } from 'react-router-dom'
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
  createRecordingGroup: vi.fn(),
}))

function renderDialog(onClose = vi.fn()) {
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
          onClose={onClose}
        />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return onClose
}

function LocationProbe() {
  const { pathname, search } = useLocation()
  return <div data-testid="location">{pathname + search}</div>
}

function addToGroup(error?: ApiError) {
  if (error) vi.mocked(addGroupMember).mockRejectedValue(error)
  else vi.mocked(addGroupMember).mockResolvedValue()
  renderDialog()
  fireEvent.click(
    screen.getByRole('button', { name: i18n.t('fusionGroupContext.wholeGroupPlus', { activity: 'Second leg' }) }),
  )
}

describe('FusionGroupContextDialog', () => {
  afterEach(() => vi.clearAllMocks())

  it.each([
    ['multisport_leg', 'multisportLegMessage'],
    ['fusion_busy', 'fusionInProgressMessage'],
    ['fusion_source', 'fusionSourceMessage'],
    [undefined, 'alreadyInOtherGroupMessage'],
  ])('explains a conflict with code %s', async (code, message) => {
    addToGroup(new ApiError(409, '', { status: 409, code }))
    await vi.waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: i18n.t(`fusionGroupContext.toasts.${message}`) }),
      ),
    )
  })

  it('names a failure without a known reason', async () => {
    addToGroup(new ApiError(500, 'down', { status: 500 }))
    await vi.waitFor(() =>
      expect(addToast).toHaveBeenCalledWith(
        expect.objectContaining({ title: i18n.t('fusionGroupContext.toasts.groupFailedTitle') }),
      ),
    )
  })

  it('explains adding without a fusion in the text', () => {
    renderDialog()
    expect(screen.getByText(i18n.t('fusionGroupContext.groupOnlyHint'))).toBeInTheDocument()
  })

  it('opens the fusion of the group after adding the activity', async () => {
    addToGroup()
    await vi.waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/fusion?group=g'))
    expect(addGroupMember).toHaveBeenCalledWith('g', 'b')
  })

  it('adds the activity to the group without a fusion', async () => {
    vi.mocked(addGroupMember).mockResolvedValue()
    const onClose = renderDialog()
    fireEvent.click(screen.getByRole('button', { name: i18n.t('fusionGroupContext.groupOnly') }))

    await vi.waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(addGroupMember).toHaveBeenCalledWith('g', 'b')
    expect(addToast).toHaveBeenCalledWith({ type: 'success', title: i18n.t('fusionGroupContext.toasts.grouped') })
    expect(screen.getByTestId('location')).toHaveTextContent(/^\/$/)
  })

  it('stays open when the activity cannot join', async () => {
    vi.mocked(addGroupMember).mockRejectedValue(new ApiError(409, '', { status: 409 }))
    const onClose = renderDialog()
    fireEvent.click(screen.getByRole('button', { name: i18n.t('fusionGroupContext.groupOnly') }))

    await vi.waitFor(() => expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(onClose).not.toHaveBeenCalled()
  })
})
