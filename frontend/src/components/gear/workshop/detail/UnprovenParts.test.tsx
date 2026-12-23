import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { records, workshopRow } from '@/test/workshopDetailFixtures'
import { UnprovenParts } from './UnprovenParts'

const hooks = vi.hoisted(() => ({ records: vi.fn(), discard: vi.fn() }))
vi.mock('../useRecords', async importOriginal => ({
  ...(await importOriginal<typeof import('../useRecords')>()),
  useRecords: hooks.records,
}))
vi.mock('@/api/workshop', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/workshop')>()),
  useDiscardProposal: () => ({ mutate: hooks.discard, reset: vi.fn(), isPending: false, isError: false }),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const unclear = { state: 'unknown', free: false, active: false, reminders: true, presumedGearId: 'bike' } as const
const chain = workshopRow('part', 'chain', 'Chain', { number: 3, today: unclear, at: unclear })
const proposal = workshopRow('part', 'crank', 'Kettenradgarnitur Alpha', {
  typeKey: 'Kettenradgarnitur',
  review: 'pending_review',
  today: unclear,
  at: unclear,
})
const onReview = vi.fn()
const onMounting = vi.fn()
const onStart = vi.fn()

function show(items = [chain, proposal]) {
  hooks.records.mockImplementation((query: { mount?: string }) =>
    records({ items: query.mount === 'presumed' ? items : [] }),
  )
  return render(
    <UnprovenParts
      gearId="bike"
      gearName="Trail bike"
      zone="UTC"
      onReview={onReview}
      onMounting={onMounting}
      onStart={onStart}
    />,
  )
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.clearAllMocks()
})

describe('UnprovenParts', () => {
  it('shows nothing while every part has a proven place', () => {
    expect(show([]).container.innerHTML).toBe('')
  })

  it('tells parts of the same name apart by brand and model', () => {
    const made = (id: string, brand: string, model: string) =>
      workshopRow('part', id, 'Chain Alpha', { brand, model, today: unclear, at: unclear })
    show([made('first', 'Example', 'Alpha'), made('second', 'Sample', 'Alpha'), { ...proposal, brand: 'Example' }])
    expect(screen.getAllByRole('listitem').map(item => item.querySelector('p + p')?.textContent)).toEqual([
      'Chain · Example',
      'Chain · Sample',
      'Unknown part type: “Kettenradgarnitur” · Example',
    ])
  })

  it('offers the mounting of an unproven part and the common start of the equipment', () => {
    show()
    const row = screen.getByText('Chain #3').closest('li') as HTMLElement
    fireEvent.click(within(row).getByRole('button', { name: 'Check mounting' }))
    expect(onMounting).toHaveBeenCalledWith(chain)
    fireEvent.click(screen.getByRole('button', { name: 'Set the start for several parts' }))
    expect(onStart).toHaveBeenCalledOnce()
  })

  it('confirms an import only with a chosen part type', () => {
    show()
    expect(screen.getByText('Unknown part type: “Kettenradgarnitur”')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Choose part type' }))
    const dialog = within(screen.getByRole('dialog'))
    const submit = dialog.getByRole('button', { name: 'Review changes' }) as HTMLButtonElement
    expect(submit.disabled).toBe(true)
    const field = dialog.getByLabelText('Type')
    fireEvent.focus(field)
    fireEvent.change(field, { target: { value: 'bike.crank_arms' } })
    fireEvent.keyDown(field, { key: 'ArrowDown' })
    fireEvent.keyDown(field, { key: 'Enter' })
    expect(submit.disabled).toBe(false)
    fireEvent.click(submit)
    expect(onReview).toHaveBeenCalledWith(
      [
        expect.objectContaining({
          kind: 'approve',
          target: proposal.target,
          data: { identity: { typeKey: 'bike.crank_arms', condition: 'used', approveProposal: true } },
        }),
      ],
      expect.any(Function),
    )
  })

  it('discards an import only after a confirmation', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(hooks.discard).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Discard' }))
    expect(hooks.discard).toHaveBeenCalledWith('crank', expect.anything())
  })
})
