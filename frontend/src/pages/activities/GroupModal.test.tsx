import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { GroupModal } from './GroupModal'

function create(response: Response) {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
  render(<GroupModal hasFusion activityIds={['a', 'b']} onClose={() => {}} onGrouped={() => {}} />)
  expect(screen.getByText(i18n.t('activities.groupModal.fusion'))).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.groupModal.create') }))
}

describe('GroupModal', () => {
  afterEach(() => vi.unstubAllGlobals())

  it.each([
    ['activity_in_recording_group', 'activities.groupModal.severalRecordings'],
    ['release_recordings', 'activities.groupModal.releaseFirst'],
    ['independent_fusions', 'activities.groupModal.independentFusions'],
    ['fusion_source', 'activities.groupModal.source'],
    ['fusion_busy', 'groupMerge.busy'],
    ['groups_changed', 'recordingCards.changed'],
    ['activity_has_legs', 'activities.groupModal.alreadyMultisport'],
  ])('explains the rejection %s', async (code, text) => {
    create(
      new Response(JSON.stringify({ status: 409, code }), {
        status: 409,
        headers: { 'Content-Type': 'application/problem+json' },
      }),
    )
    const message = i18n.t(text)
    expect(message).not.toEqual(text)
    if (code === 'fusion_busy')
      expect(message).toBe('Die Gruppen können gerade nicht geändert werden. Versuche es gleich noch einmal.')
    expect(await screen.findByText(message)).toBeInTheDocument()
  })

  it('focuses the input and prevents closing during a pending save', () => {
    const close = vi.fn()
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise(() => {})),
    )
    render(<GroupModal activityIds={['a', 'b']} hasFusion={false} onClose={close} onGrouped={vi.fn()} />)
    const input = screen.getByRole('textbox', { name: i18n.t('activities.groupModal.nameLabel') })
    expect(input).toHaveFocus()
    expect(screen.queryByText(i18n.t('activities.groupModal.fusion'))).not.toBeInTheDocument()
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(screen.getByRole('button', { name: i18n.t('activities.groupModal.cancel') })).toBeDisabled()
    fireEvent.keyDown(input, { key: 'Escape' })
    fireEvent.click(screen.getByRole('dialog').firstElementChild!)
    expect(close).not.toHaveBeenCalled()
  })

  it('shows status and text of any other error', async () => {
    create(new Response('unreadable', { status: 500 }))
    expect(
      await screen.findByText(i18n.t('activities.groupModal.error', { status: 500, message: 'unreadable' })),
    ).toBeInTheDocument()
  })
})
