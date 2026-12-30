import { workshopRow } from '@/test/workshopDetailFixtures'
import { cleanup, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopOperation, WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { IdentityImpact } from './IdentityImpact'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', () => ({ useGearSchema: () => gearSchema }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

function show(target: WorkshopRow['target'], before: object, after: object) {
  const row = { target, name: 'Alt', typeKey: 'bike.chain', identity: before } as WorkshopRow
  const operation = { id: 'edit', kind: 'edit', target, data: { identity: after } } as WorkshopOperation
  render(<IdentityImpact operations={[operation]} rows={[row]} />)
  return screen.queryAllByRole('rowheader').map(header => {
    const cells = within(header.closest('tr')!).getAllByRole('cell')
    return [header, ...cells].map(cell => cell.textContent)
  })
}

it('shows old and new value of each changed field of a part and leaves the others out', () => {
  const chain = { name: 'Alt', typeKey: 'bike.chain', brand: 'Beispiel', condition: 'new', weightG: 1250 }
  expect(
    show(
      { kind: 'part', id: 'chain' },
      { ...chain, attributes: { 'bike.speeds': 11 }, freeFields: [{ key: 'f', label: 'Farbe', value: 'rot' }] },
      { ...chain, name: 'Neu', weightG: 1240, purchasedAt: '2026-08-21', attributes: { 'bike.speeds': 12 } },
    ),
  ).toEqual([
    ['Name', 'Alt', 'Neu'],
    ['Kaufdatum', '—', '21.08.2026'],
    ['Gewicht', '1.250 g', '1.240 g'],
    ['Gangzahl', '11', '12'],
    ['Farbe', 'rot', '—'],
  ])
})

it('names the sports and links of equipment', () => {
  const bike = { name: 'Rad', typeKey: 'bike' }
  expect(
    show(
      { kind: 'gear', id: 'bike' },
      { ...bike, applicableSportPredicates: [{ sport_type: 'cycling' }] },
      {
        ...bike,
        applicableSportPredicates: [{ sport_type: 'cycling', modifiers: { is_indoor: false } }],
        links: [{ url: 'https://shop.example/rad' }],
      },
    ),
  ).toEqual([
    ['Standard-Sportarten', 'Radfahren', expect.stringMatching(/^Radfahren, .+: Nein$/)],
    ['Links', '—', 'https://shop.example/rad'],
  ])
})

it('stays silent for an edit that changes nothing it can name', () => {
  const chain = { name: 'Alt', typeKey: 'bike.chain' }
  expect(show({ kind: 'part', id: 'chain' }, chain, { ...chain, brand: '' })).toEqual([])
  expect(screen.queryByRole('heading')).toBeNull()
})

it('lists a changed or removed type and template by name', () => {
  const template = (key: string, name: string) => ({ key, labels: { de: name } })
  const wheel = (typeKey: string, layout?: ReturnType<typeof template>, name?: string) => ({
    name: 'Rad',
    typeKey,
    templateKey: layout?.key,
    labels: name && { de: name },
    definition: { typeKey, template: layout },
  })
  const target = { kind: 'part', id: 'wheel' }
  const own = template('personal.disc', 'Eigenes Laufrad')
  expect(show(target, wheel('personal.own', own, 'Mein Rad'), wheel('bike.wheel', undefined, 'Laufrad'))).toEqual([
    ['Typ', 'Mein Rad', 'Laufrad'],
    ['Baugruppenvorlage', 'Eigenes Laufrad', '—'],
  ])
  cleanup()
  const other = template('personal.other', 'Eigenes Laufrad')
  expect(show(target, wheel('bike.wheel', own), wheel('bike.wheel', other))).toEqual([
    ['Baugruppenvorlage', 'Eigenes Laufrad', 'Eigenes Laufrad'],
  ])
  cleanup()
  const bike = { ...wheel('personal.tourer', undefined, 'Tourer'), name: 'Tourenrad' }
  expect(show({ kind: 'gear', id: 'bike' }, bike, { ...bike, typeKey: 'bike' })).toEqual([['Typ', 'Tourer', 'Fahrrad']])
})

const creation = (id: string, identity: object) =>
  ({
    id: `create-${id}`,
    kind: 'create',
    target: { kind: 'part', id },
    data: { identity },
  }) as unknown as WorkshopOperation

it('shows everything entered for a new part', () => {
  const chain = { name: 'Neue Kette', typeKey: 'bike.chain', brand: 'Beispiel', weightG: 250, notes: 'Aus dem Regal' }
  render(<IdentityImpact operations={[creation('chain', chain)]} rows={[]} />)
  for (const text of ['Beispiel', '250 g', 'Aus dem Regal']) expect(screen.getByText(text)).toBeTruthy()
  expect(screen.queryByText('Neue Kette')).toBeNull()
})

it('keeps the entries of several new parts apart by name', () => {
  const operations = ['Reifen vorn', 'Reifen hinten'].map((name, index) =>
    creation(`${index}`, { name, typeKey: 'bike.chain', brand: `Marke ${index}` }),
  )
  render(<IdentityImpact operations={operations} rows={[]} />)
  for (const [index, name] of ['Reifen vorn', 'Reifen hinten'].entries()) {
    const entry = screen.getByText(new RegExp(name)).closest('details')!
    expect(within(entry).getByText(`Marke ${index}`)).toBeTruthy()
  }
})

it('previews the confirmed remote functions for each device, including a cleared selection', () => {
  const rows = ['A', 'B'].map(id =>
    workshopRow('part', id, id, {
      typeKey: 'bike.handlebar_remote',
      attributes: { 'bike.remote_functions': ['seatpost'] },
    }),
  )
  const move = {
    id: 'mount',
    kind: 'move',
    target: rows[0].target,
    data: {
      moves: [
        { partId: 'A', remoteFunctions: ['fork', 'shock'] },
        { partId: 'B', remoteFunctions: [] },
      ],
    },
  } as WorkshopOperation
  render(<IdentityImpact operations={[move]} rows={rows} />)
  expect(screen.getByText('Federgabel, Dämpfer')).toBeTruthy()
  expect(screen.getByText('—')).toBeTruthy()
  expect(screen.queryByText('Sattelstütze')).toBeNull()
})
