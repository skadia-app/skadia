import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { GroupModal } from './GroupModal'

function create(response: Response) {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
  render(<GroupModal activityIds={['a', 'b']} onClose={() => {}} onGrouped={() => {}} />)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.groupModal.create') }))
}

describe('GroupModal', () => {
  afterEach(() => vi.unstubAllGlobals())

  it.each([
    ['activity_in_recording_group', 'activities.groupModal.severalRecordings'],
    ['activity_has_legs', 'activities.groupModal.alreadyMultisport'],
  ])('explains the rejection %s', async (code, text) => {
    create(
      new Response(JSON.stringify({ status: 409, code }), {
        status: 409,
        headers: { 'Content-Type': 'application/problem+json' },
      }),
    )
    expect(await screen.findByText(i18n.t(text))).toBeInTheDocument()
  })

  it('shows status and text of any other error', async () => {
    create(new Response('unreadable', { status: 500 }))
    expect(
      await screen.findByText(i18n.t('activities.groupModal.error', { status: 500, message: 'unreadable' })),
    ).toBeInTheDocument()
  })
})
