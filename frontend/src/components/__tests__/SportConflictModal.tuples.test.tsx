import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { Activity } from '@/api/types'
import { ApiError } from '@/api/client'
import { INVALID_SPORT_TUPLE_CODE } from '@/api/sportConflict'
import { sportConflictTupleLabel } from '@/lib/sportConflict'
import SportConflictModal from '../SportConflictModal'

const mocks = vi.hoisted(() => ({
  resolveSportConflict: vi.fn(),
  addToast: vi.fn(),
  apiFetch: vi.fn(),
}))

vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  apiFetch: mocks.apiFetch,
}))

vi.mock('@/api/sportConflict', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/sportConflict')>()),
  resolveSportConflict: mocks.resolveSportConflict,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

type ConflictMeta = NonNullable<Activity['sport_conflict']>

const activityWithConflict = (conflict: Partial<ConflictMeta>): Activity =>
  ({
    id: 'activity-1',
    sport_type: 'running',
    sub_type: null,
    sport_conflict_pending: true,
    sport_conflict: { platform_source: 'strava', file_source: 'fit', ...conflict },
  }) as Activity

const label = (sportType: string, subType = '', modifiers: { isElectric?: boolean; isIndoor?: boolean } = {}) =>
  sportConflictTupleLabel(
    {
      sportType,
      subType,
      isElectric: modifiers.isElectric ?? false,
      isIndoor: modifiers.isIndoor ?? false,
      isVirtual: false,
    },
    'en',
  )

function renderModal(activity: Activity, props: Partial<Parameters<typeof SportConflictModal>[0]> = {}) {
  const onResolved = vi.fn()
  render(<SportConflictModal activity={activity} open onClose={vi.fn()} onResolved={onResolved} {...props} />)
  return { onResolved }
}

const applyButton = () => screen.getByRole('button', { name: 'Apply' })
const sportList = () => within(screen.getByTestId('sport-conflict-sport-list'))

describe('SportConflictModal source tuples', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mocks.resolveSportConflict.mockReset()
    mocks.addToast.mockReset()
    mocks.apiFetch.mockReset()
  })

  it('routes a non-selectable source tuple to the picker instead of selecting it', async () => {
    renderModal(activityWithConflict({ platform_sport: 'training', platform_is_indoor: true, file_sport: 'running' }))

    fireEvent.click(screen.getByRole('button', { name: /Choose a specific sport/ }))

    expect(applyButton()).toBeDisabled()
    expect(screen.getByRole('textbox')).toHaveFocus()
    expect(screen.getByText(/can't be applied as is/)).toBeInTheDocument()
    // The list is narrowed to the training family.
    expect(sportList().getByRole('button', { name: /Training › Stretching/ })).toBeInTheDocument()
    expect(sportList().queryByRole('button', { name: /^Running/ })).not.toBeInTheDocument()

    fireEvent.click(sportList().getByRole('button', { name: /Training › Stretching/ }))
    fireEvent.click(applyButton())

    await waitFor(() => expect(mocks.resolveSportConflict).toHaveBeenCalledTimes(1))
    expect(mocks.resolveSportConflict).toHaveBeenCalledWith(
      'activity-1',
      expect.objectContaining({ sport_type: 'training', sub_type: 'flexibility_training' }),
    )
  })

  it('shows all sports again on request and while searching', () => {
    renderModal(activityWithConflict({ platform_sport: 'training', file_sport: 'running' }))

    fireEvent.click(screen.getByRole('button', { name: /Choose a specific sport/ }))
    expect(sportList().queryByRole('button', { name: /^Running/ })).not.toBeInTheDocument()

    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'runn' } })
    expect(sportList().getAllByRole('button', { name: /^Running/ }).length).toBeGreaterThan(0)

    fireEvent.change(screen.getByRole('textbox'), { target: { value: '' } })
    expect(sportList().queryByRole('button', { name: /^Running/ })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Show all sports' }))
    expect(sportList().getAllByRole('button', { name: /^Running/ }).length).toBeGreaterThan(0)
  })

  it('opens on the family of the requested source', () => {
    renderModal(activityWithConflict({ platform_sport: 'running', file_sport: 'training' }), {
      initialFocusSide: 'file',
    })

    expect(screen.getByText(/can't be applied as is/)).toBeInTheDocument()
    expect(sportList().getByRole('button', { name: /Training › Stretching/ })).toBeInTheDocument()
    expect(sportList().queryByRole('button', { name: /^Running/ })).not.toBeInTheDocument()
  })

  it('applies a selectable source with its subtype and modifiers', async () => {
    mocks.resolveSportConflict.mockResolvedValue({ status: 'resolved' })
    const { onResolved } = renderModal(
      activityWithConflict({
        platform_sport: 'cycling',
        platform_sub_type: 'mountain',
        platform_is_electric: true,
        file_sport: 'cycling',
        file_sub_type: 'road',
      }),
    )

    const quickPicks = screen.getAllByRole('button', { name: label('cycling', 'road') })
    fireEvent.click(quickPicks[0])
    fireEvent.click(applyButton())

    await waitFor(() => expect(onResolved).toHaveBeenCalled())
    expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', {
      sport_type: 'cycling',
      sub_type: 'road',
      is_electric: false,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it('labels and applies the taxonomy default modifiers of a source', async () => {
    mocks.resolveSportConflict.mockResolvedValue({ status: 'resolved' })
    const { onResolved } = renderModal(
      activityWithConflict({ platform_sport: 'running', platform_sub_type: 'treadmill', file_sport: 'cycling' }),
    )

    const treadmill = label('running', 'treadmill', { isIndoor: true })
    expect(treadmill).toContain('Indoor')
    fireEvent.click(screen.getByRole('button', { name: treadmill }))
    fireEvent.click(applyButton())

    await waitFor(() => expect(onResolved).toHaveBeenCalled())
    expect(mocks.resolveSportConflict).toHaveBeenCalledWith('activity-1', {
      sport_type: 'running',
      sub_type: 'treadmill',
      is_electric: false,
      is_indoor: true,
      is_virtual: false,
    })
  })

  it('closes with an error message when the conflict cannot be loaded', async () => {
    mocks.apiFetch.mockResolvedValue(new Response('boom', { status: 500 }))
    const onClose = vi.fn()
    render(
      <SportConflictModal
        activity={{ id: 'activity-1', sport_conflict_pending: true }}
        open
        onClose={onClose}
        onResolved={vi.fn()}
      />,
    )

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'error', title: "Couldn't load the sport conflict" }),
    )
  })

  it('keeps the conflict open with an actionable message when the API rejects the tuple', async () => {
    mocks.resolveSportConflict.mockRejectedValue(
      new ApiError(400, 'non-selectable sport tuple', { code: INVALID_SPORT_TUPLE_CODE }),
    )
    const { onResolved } = renderModal(activityWithConflict({ platform_sport: 'cycling', file_sport: 'running' }))

    fireEvent.click(screen.getAllByRole('button', { name: label('cycling') })[0])
    fireEvent.click(applyButton())

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', title: "This sport can't be applied" }),
      ),
    )
    expect(onResolved).not.toHaveBeenCalled()
    expect(applyButton()).toBeDisabled()
    expect(screen.getByText(/can't be applied as is/)).toBeInTheDocument()
  })

  it.each([
    ['a server error', new ApiError(500, 'boom')],
    ['a 400 without the tuple code', new ApiError(400, 'missing activity ID', { detail: 'missing activity ID' })],
  ])('keeps the generic failure message for %s', async (_name, error) => {
    mocks.resolveSportConflict.mockRejectedValue(error)
    renderModal(activityWithConflict({ platform_sport: 'cycling', file_sport: 'running' }))

    fireEvent.click(screen.getAllByRole('button', { name: label('cycling') })[0])
    fireEvent.click(applyButton())

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Failed to resolve' })),
    )
  })

  it('never offers a non-selectable source tuple as a direct quick-pick', () => {
    for (const [sportType, subType] of [
      ['training', ''],
      ['skiing', ''],
      ['transition', 'bike_to_run_transition'],
      ['unknown', ''],
    ]) {
      const { unmount } = render(
        <SportConflictModal
          activity={activityWithConflict({
            platform_sport: sportType,
            platform_sub_type: subType,
            file_sport: 'running',
          })}
          open
          onClose={vi.fn()}
          onResolved={vi.fn()}
        />,
      )
      const cards = screen.getAllByRole('button', { name: /Choose a specific sport/ })
      expect(cards).toHaveLength(1)
      fireEvent.click(cards[0])
      expect(applyButton()).toBeDisabled()
      expect(within(cards[0]).getByText('Choose a specific sport')).toBeInTheDocument()
      unmount()
    }
  })
})
