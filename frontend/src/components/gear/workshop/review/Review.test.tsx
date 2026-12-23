import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { WorkshopPreview } from '@/api/workshop'
import { ReviewImpact } from './ReviewImpact'
import type { ReviewChange } from './reviewTypes'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const at = '2026-03-29T10:00:00Z'
const gear = { kind: 'gear', id: 'legacy-chain' }
const part = { kind: 'part', id: 'real-chain' }
const changes: ReviewChange[] = [
  {
    kind: 'conversion',
    at,
    target: gear,
    data: {
      conversion: {
        action: 'link',
        partId: part.id,
        confirmIdentity: true,
        additionalActivities: ['already-confirmed'],
      },
    },
  },
]
function issue(code: string, parameters: Record<string, unknown> = {}) {
  return { key: code, code, target: gear, severity: 'blocking', parameters }
}
function preview(issues: WorkshopPreview['issues']): WorkshopPreview {
  return { revision: '2', digest: 'preview', impact: [], issues, operations: [] }
}

it('amends the existing batch with the selected duplicate-event decision', () => {
  const onAmend = vi.fn()
  const from = {
    record: { id: 'service-a', kind: 'operation' },
    target: gear,
    kind: 'service',
    at,
    hundredths: 4000,
    currency: 'EUR',
  }
  const to = { ...from, record: { id: 'service-b', kind: 'operation' }, target: part }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([issue('conversionDuplicateEvent', { conflict: { source: from, target: to } })])}
      onAmend={onAmend}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: 'Dasselbe Ereignis' }))
  expect(onAmend).toHaveBeenCalledWith([
    {
      ...changes[0],
      data: {
        conversion: {
          action: 'link',
          partId: part.id,
          confirmIdentity: true,
          additionalActivities: ['already-confirmed'],
          eventChoices: [{ source: from.record, target: to.record, decision: 'same' }],
        },
      },
    },
  ])
})

it('names both sides of a possible duplicate with their price, also without a currency', () => {
  const event = { target: gear, at, record: { id: 'a', kind: 'operation' } }
  const show = (from: object, to: object) => {
    const conflict = { source: { ...event, ...from }, target: { ...event, ...to, record: { id: 'b' } } }
    const { container, unmount } = render(
      <ReviewImpact
        changes={changes}
        preview={preview([issue('conversionDuplicateEvent', { conflict })])}
        onAmend={vi.fn()}
      />,
    )
    const text = container.textContent
    unmount()
    return text
  }
  const priced = show(
    { kind: 'posting', key: 'purchase', amount: '12.5', currency: 'EUR' },
    { kind: 'service', key: 'no-such-key', amount: '12.5' },
  )
  expect(priced).toMatch(/Kauf · .*12,50\s€/)
  expect(priced).toMatch(/Wartung · .*12,50 · Betrag ohne Währung/)
  const measured = show({ kind: 'measurement', key: 'no-such-key' }, { kind: 'service', key: 'wax', hundredths: 4000 })
  expect(measured).toMatch(/Messwert · /)
  expect(measured).toMatch(/Wachsen · .*40,00 · Betrag ohne Währung/)
  expect(priced + measured).not.toMatch(/purchase|posting|measurement|wax|no-such-key/)
})

it('names the role of converted assignments and links the activity only where it can be opened', () => {
  const converted = {
    ...preview([]),
    operations: [
      {
        kind: 'conversion',
        target: gear,
        data: {
          conversion: {
            action: 'link',
            sourceGearId: gear.id,
            sourceTypeKey: 'bike',
            partId: part.id,
            assignments: [{ activityId: 'ride', roleKey: 'primary' }],
          },
        },
      },
    ],
  } as unknown as Parameters<typeof ReviewImpact>[0]['preview']
  const onActivity = vi.fn()
  const { rerender } = render(<ReviewImpact preview={converted} />)
  expect(screen.getByText('Hauptausrüstung')).toBeInTheDocument()
  expect(screen.queryByText('Aktivität öffnen')).toBeNull()
  rerender(<ReviewImpact preview={converted} onActivity={onActivity} />)
  fireEvent.click(screen.getByText('Aktivität öffnen'))
  expect(onActivity).toHaveBeenCalledWith('ride')
})

it('names the suggested part that keeps a conversion from going on', () => {
  const issue = {
    key: 'proposal',
    code: 'conversionProposal',
    target: gear,
    severity: 'block',
    parameters: { id: 'suggested', name: 'Kassette 11-34' },
  }
  render(<ReviewImpact preview={preview([issue] as unknown as Parameters<typeof preview>[0])} />)
  const point = screen.getByRole('region', { name: 'Vorgeschlagenes Teil bestätigen oder verwerfen' })
  expect(within(point).getByText('Kassette 11-34')).toBeInTheDocument()
})

it('names a replaced mounting with dates in the format of the account', () => {
  const mount = { partId: part.id, gearId: 'bike', position: 'chain', start: at, end: '2026-04-02T08:30:00Z' }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([issue('conversionReplacedMount', { conflict: { mount } })])}
      zone="Europe/Berlin"
    />,
  )
  expect(screen.getByText(/29\.03\.2026, 12:00 – 02\.04\.2026, 10:30/)).toBeVisible()
})

it('compares contradictory opening balances and sends only the chosen source', () => {
  const onAmend = vi.fn()
  const opening = { target: gear, at, estimated: false, source: 'manual', value: 300_000 }
  render(
    <ReviewImpact
      changes={changes}
      preview={preview([
        issue('conversionOpening', {
          source: { distance_m: opening },
          target: { distance_m: { ...opening, target: part, value: 320_000 } },
        }),
      ])}
      onAmend={onAmend}
    />,
  )
  const submit = screen.getByRole('button', { name: 'Änderungen prüfen' })
  expect(submit).toBeDisabled()
  fireEvent.click(screen.getByRole('radio', { name: /Zielteil.*320/ }))
  fireEvent.click(submit)
  expect(onAmend).toHaveBeenCalledWith([
    expect.objectContaining({
      data: { conversion: expect.objectContaining({ openingChoices: { distance_m: 'target' } }) },
    }),
  ])
})
