import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactElement } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { Gear, GearComponent } from '@/api/types'
import type { WorkshopIdentityInput, WorkshopRow } from '@/api/workshop'
import type { WorkshopCounter } from '@/api/workshop'
import { getActiveSchema } from '@/lib/gearSchema'
import {
  equipmentCreateChanges,
  effectiveEquipment,
  equipmentEditChanges,
  equipmentGeometryChanges,
  equipmentSportsChanges,
} from './equipmentModel'
import { EquipmentError } from './equipmentTypes'
import { EquipmentEditor } from './EquipmentEditor'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const schema = getActiveSchema()
const at = '2024-02-01T14:00:00Z'
const time = { at }
const target = { kind: 'gear', id: 'existing' }
const where = { state: 'active', free: false, active: true, reminders: true } as const
const gear: Gear = {
  id: target.id,
  user_id: 'owner',
  name: 'Alias',
  type: 'e_bike',
  scope: 'bike',
  brand: 'Legacy brand',
  status: 'active',
  is_retired: false,
  total_distance_m: 0,
  total_elevation_gain_m: 0,
  total_elevation_loss_m: 0,
  total_time_s: 0,
  total_moving_time_s: 0,
  total_activities: 0,
  created_at: at,
  applicable_sport_predicates: [{ sport_type: 'cycling' }],
}
const row: WorkshopRow = {
  target,
  name: 'Tourenrad',
  typeKey: 'bike',
  scope: 'bike',
  review: 'confirmed',
  today: where,
  at: where,
  totals: {},
  lifetime: {},
  identity: {
    name: 'Tourenrad',
    typeKey: 'bike',
    scope: 'bike',
    condition: 'used',
    notes: 'Sitzhöhe notiert',
    attributes: { 'bike.geometry': { reach: 30 }, 'legacy.field': 'retained' },
    modifiers: { is_electric: true },
    applicableSportPredicates: [{ sport_type: 'cycling', sub_type: 'mountain', modifiers: { is_electric: true } }],
    freeFields: [{ key: 'idTag', label: 'Kennzeichen', value: '01' }],
    definition: { target, typeKey: 'bike', scope: 'bike' },
  },
}

function show(element: ReactElement) {
  return render(<QueryClientProvider client={new QueryClient()}>{element}</QueryClientProvider>)
}

it('edits the confirmed workshop identity through GearForm while preserving legacy metadata and explicit blanks', () => {
  const onReview = vi.fn()
  show(<EquipmentEditor intent="edit" at={at} gear={gear} row={row} onClose={vi.fn()} onReview={onReview} />)
  expect(screen.getByLabelText('Name *')).toHaveValue('Tourenrad')
  expect(screen.getByLabelText('Marke')).toHaveValue('')
  fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Reiserad' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview).toHaveBeenCalledWith([
    expect.objectContaining({
      target,
      at,
      kind: 'edit',
      data: {
        identity: expect.objectContaining({
          name: 'Reiserad',
          typeKey: 'bike',
          brand: undefined,
          condition: 'used',
          attributes: row.identity?.attributes,
          modifiers: { is_electric: true },
          applicableSportPredicates: row.identity?.applicableSportPredicates,
          freeFields: row.identity?.freeFields,
        }),
      },
    }),
  ])
})

it('offers the fields the template of the equipment adds', () => {
  const template = schema.templates!.find(item => item.key === 'bike')!
  const identity = {
    ...row.identity!,
    templateKey: template.key,
    attributes: { 'bike.speeds': 12 },
    definition: { ...row.identity!.definition, template },
  }
  const onReview = vi.fn()
  show(<EquipmentEditor intent="edit" at={at} row={{ ...row, identity }} onClose={vi.fn()} onReview={onReview} />)
  const speeds = screen.getByDisplayValue('12')
  expect(speeds).toHaveAccessibleName(/Gangzahl/)
  fireEvent.change(speeds, { target: { value: '11' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview.mock.lastCall?.[0][0].data.identity.attributes).toMatchObject({ 'bike.speeds': 11 })
})

it('routes unresolved component-shaped equipment to reconciliation', () => {
  const onClassify = vi.fn()
  show(
    <EquipmentEditor
      intent="edit"
      at={at}
      row={{ ...row, classification: 'componentOnly', typeKey: 'bike.chain' }}
      onClose={vi.fn()}
      onReview={vi.fn()}
      onClassify={onClassify}
    />,
  )
  expect(screen.queryByLabelText('Name *')).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Zur Klärung' }))
  expect(onClassify).toHaveBeenCalledOnce()
})

it('retains the selected category and subtype for free-form equipment', () => {
  const onReview = vi.fn()
  show(<EquipmentEditor intent="create" at={at} categoryScope="diving" onClose={vi.fn()} onReview={onReview} />)
  fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Reise-Dose' } })
  const type = screen.getByRole('combobox', { name: 'Typ' })
  fireEvent.focus(type)
  fireEvent.change(type, { target: { value: 'Dose' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview).toHaveBeenCalledWith(
    [
      expect.objectContaining({
        kind: 'create',
        data: { identity: expect.objectContaining({ typeKey: 'other', scope: 'diving', subType: 'Dose' }) },
      }),
    ],
    expect.objectContaining({ gearRef: 'equipment' }),
  )
})

it('creates initial openings, mounts a catalog-matched slot and reports unmatched parts in storage', () => {
  const component = {
    id: '',
    gear_id: '',
    name: 'Kette',
    type: 'bike.chain',
    slot_key: 'chain',
    status: 'active',
    installed_at: at,
    is_retired: false,
    total_distance_m: 0,
    total_elevation_gain_m: 0,
    total_elevation_loss_m: 0,
    total_time_s: 0,
    total_moving_time_s: 0,
    total_activities: 0,
  } satisfies GearComponent
  const { changes, context } = equipmentCreateChanges(
    { name: 'Neues Rad', type: 'bike', components: [component, { ...component, slot_key: null, name: 'Reserve' }] },
    [{ metric: 'distance_m', value: 0 }],
    time,
    schema,
    { followUp: { kind: 'capture' } },
  )
  expect(changes.map(item => item.kind)).toEqual(['create', 'create', 'move', 'create', 'opening'])
  expect(changes[0]?.data).toEqual({
    identity: expect.objectContaining({ templateKey: schema.templates?.find(item => item.gearType === 'bike')?.key }),
  })
  expect(changes[2]?.data).toEqual({
    moves: [{ partId: 'component-1', gearId: 'equipment', slot: 'chain' }],
  })
  expect(changes[4]?.data).toEqual({ balances: { distance_m: 0 }, estimated: false })
  expect(context).toEqual({ gearRef: 'equipment', followUp: { kind: 'capture' }, storedParts: ['Reserve'] })
})

it('does not lay out new equipment by a template that is no longer offered', () => {
  const hidden = { ...schema, templates: schema.templates?.map(template => ({ ...template, hidden: true })) }
  const part = { name: 'Kette', type: 'bike.chain', slot_key: 'chain' } as GearComponent
  const { changes, context } = equipmentCreateChanges(
    { name: 'Rad', type: 'bike', components: [part] },
    [],
    time,
    hidden,
  )
  expect(changes.map(item => item.kind)).toEqual(['create', 'create'])
  expect(context.storedParts).toEqual(['Kette'])
})

it('asks only for openings the journal does not hold yet and accepts zero', () => {
  const reading = { source: 'manual', estimated: false, target, at, value: 500 }
  const evidence = { value: 0, minimum: 0, missing: 0, conflicts: 0, provisional: false }
  const counter: WorkshopCounter = {
    value: 500,
    minimum: 500,
    unattributed: 0,
    source: 'opening',
    complete: true,
    certainty: 'exact',
    historyGap: false,
    missingReadings: 0,
    conflict: false,
    estimated: false,
    provisional: false,
    before: evidence,
    after: evidence,
    opening: reading,
  }
  const showOpenings = (source: string) =>
    show(
      <EquipmentEditor
        intent="opening"
        at={at}
        row={{ ...row, lifetime: { distance_m: { ...counter, opening: { ...reading, source } } } }}
        onClose={vi.fn()}
        onReview={onReview}
      />,
    )
  const onReview = vi.fn()
  // A balance carried over from before the switch can be replaced.
  const carried = showOpenings('legacy')
  fireEvent.change(screen.getByLabelText('Distanz (km)'), { target: { value: '0' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview).toHaveBeenCalledWith([
    expect.objectContaining({ kind: 'opening', at, data: { balances: { distance_m: 0 }, estimated: false } }),
  ])
  carried.unmount()
  showOpenings('manual')
  expect(screen.queryByLabelText('Distanz (km)')).toBeNull()
  expect(screen.getByText('Erfasste Anfangsstände änderst du in der Historie.')).toBeInTheDocument()
  expect(screen.getByLabelText('Höhenmeter (m)')).toBeInTheDocument()
})

it('preserves canonical geometry keys and can explicitly clear the sports list', () => {
  const withGeometry = {
    ...schema,
    attributes: schema.attributes.map(attribute =>
      attribute.key === 'bike.geometry'
        ? { ...attribute, subfields: [{ key: 'reach', labelDe: 'Reach', valueType: 'number' }] }
        : attribute,
    ),
  }
  expect(equipmentGeometryChanges({ row }, { geometry: { reach: 40 } }, time, withGeometry)).toEqual([
    expect.objectContaining({
      data: {
        identity: expect.objectContaining({
          attributes: { 'bike.geometry': { reach: 40 }, 'legacy.field': 'retained' },
        }),
      },
    }),
  ])
  expect(equipmentSportsChanges({ row }, [], time, schema)).toEqual([
    expect.objectContaining({ data: { identity: expect.objectContaining({ applicableSportPredicates: [] }) } }),
  ])
})

it('says how many parts stay on retired equipment and stores them on request', () => {
  const onReview = vi.fn()
  const place = { ...where, state: 'mounted' as const, gearId: target.id }
  const part = (id: string, parentId?: string): WorkshopRow => ({
    ...row,
    target: { kind: 'part', id },
    at: { ...place, parentId },
  })
  const mounted = { parts: [part('wheel'), part('tire', 'wheel'), part('saddle')], pending: false }
  const props = { row, at, mounted, onReview, onClose: vi.fn() }
  show(<EquipmentEditor intent="status" {...props} status="retired" />)
  expect(screen.getByRole('group', { name: '3 Teile sind noch montiert' })).toBeInTheDocument()
  const review = () => fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  review()
  expect(onReview.mock.lastCall?.[0]).toMatchObject([{ kind: 'status', data: { state: 'retired' } }])
  fireEvent.click(screen.getByRole('radio', { name: /Alle einlagern/ }))
  review()
  // The tire stays on its wheel.
  expect(onReview.mock.lastCall?.[0]).toMatchObject([
    { kind: 'move', data: { moves: [{ partId: 'wheel' }, { partId: 'saddle' }] } },
    { kind: 'status', data: { state: 'retired' } },
  ])
  fireEvent.change(screen.getByRole('combobox'), { target: { value: 'stored' } })
  expect(screen.queryByRole('radio')).toBeNull()
})

it('submits status and account time zone as their own operations', () => {
  const onReview = vi.fn()
  const props = { row, at, onReview, onClose: vi.fn() }
  const first = show(<EquipmentEditor intent="status" {...props} status="retired" />)
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview).toHaveBeenCalledWith([
    expect.objectContaining({ kind: 'status', target, at, data: { state: 'retired' } }),
  ])
  first.unmount()
  show(<EquipmentEditor intent="zone" {...props} zone="UTC" />)
  fireEvent.change(screen.getByLabelText('Zeitzone der Werkstatt'), { target: { value: 'Europe/Berlin' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview).toHaveBeenLastCalledWith([
    expect.objectContaining({ kind: 'zone', target: { kind: 'account' }, at, data: { zone: 'Europe/Berlin' } }),
  ])
})

it('records the model year and links of equipment with its identity', () => {
  const onReview = vi.fn()
  const linked = {
    ...row,
    identity: { ...row.identity!, links: [{ url: 'https://shop.example/bikes/ridge.html', label: 'Händler' }] },
  }
  show(<EquipmentEditor intent="edit" at={at} gear={gear} row={linked} onClose={vi.fn()} onReview={onReview} />)
  // Equipment has a model year; trade item numbers belong to parts and consumables.
  expect(screen.queryByLabelText('EAN/GTIN')).not.toBeInTheDocument()
  fireEvent.change(screen.getByLabelText('Modelljahr'), { target: { value: '2020' } })
  expect(screen.getByLabelText('Adresse')).toHaveValue('https://shop.example/bikes/ridge.html')
  fireEvent.click(screen.getByRole('button', { name: 'Link hinzufügen' }))
  fireEvent.change(screen.getAllByLabelText('Adresse')[1], { target: { value: 'https://maker.example/ridge' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview.mock.calls[0][0][0].data.identity).toMatchObject({
    attributes: { ...row.identity?.attributes, model_year: 2020 },
    links: [{ url: 'https://shop.example/bikes/ridge.html', label: 'Händler' }, { url: 'https://maker.example/ridge' }],
  })
})

it('keeps links through edits that do not touch them and refuses invalid codes and links', () => {
  const links = [{ url: 'https://shop.example/bikes/ridge.html' }]
  const linked = { ...row, identity: { ...row.identity!, links } }
  const [sports] = equipmentSportsChanges({ gear, row: linked }, [{ sport_type: 'cycling' }], time, schema)
  expect(sports.data).toMatchObject({ identity: { links } })
  expect(() => equipmentEditChanges({ gear, row: linked }, { attributes: { model_year: 1850 } }, time, schema)).toThrow(
    EquipmentError,
  )
  expect(() =>
    equipmentEditChanges({ gear, row: linked }, { links: [{ url: 'javascript:alert(1)' }] }, time, schema),
  ).toThrow(EquipmentError)
})

it('changes, clears and keeps the serial number of equipment', () => {
  const identity = { ...row.identity!, typeKey: 'dive_tank', scope: 'diving', serialNumber: 'T-1', attributes: {} }
  const tank = { ...row, typeKey: 'dive_tank', scope: 'diving', identity }
  const saved = (patch: Parameters<typeof equipmentEditChanges>[1]) =>
    (equipmentEditChanges({ row: tank }, patch, time, schema)[0].data as { identity?: WorkshopIdentityInput }).identity
  expect(effectiveEquipment({ row: tank })?.attributes).toEqual({ serial_number: 'T-1' })
  expect(saved({ name: 'Flasche' })).toMatchObject({ serialNumber: 'T-1', attributes: {} })
  expect(saved({ attributes: { serial_number: 'T-2' } })).toMatchObject({ serialNumber: 'T-2', attributes: {} })
  expect(saved({ attributes: { volume: 12 } })?.serialNumber).toBeUndefined()
  // A type without the field cannot show the number, so it must not drop it either.
  expect(saved({ type: 'bike', scope: 'bike', attributes: {} })?.serialNumber).toBe('T-1')
})

it('offers trade item numbers instead of a model year for consumables', () => {
  const onReview = vi.fn()
  const sealant = {
    ...row,
    typeKey: 'bike.consumable.tire_sealant',
    identity: {
      ...row.identity!,
      typeKey: 'bike.consumable.tire_sealant',
      attributes: {},
      definition: { target, typeKey: 'bike.consumable.tire_sealant', scope: 'bike' },
    },
  }
  show(<EquipmentEditor intent="edit" at={at} row={sealant} onClose={vi.fn()} onReview={onReview} />)
  expect(screen.queryByLabelText('Modelljahr')).not.toBeInTheDocument()
  fireEvent.change(screen.getByLabelText('EAN/GTIN'), { target: { value: '4006381333931' } })
  fireEvent.change(screen.getByLabelText('Herstellerteilenummer'), { target: { value: 'TS-500' } })
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  expect(onReview.mock.calls[0][0][0].data.identity.attributes).toEqual({
    gtin: '4006381333931',
    manufacturer_part_number: 'TS-500',
  })
})

describe('creating equipment by type', () => {
  function create(label: string, props: Partial<Parameters<typeof EquipmentEditor>[0]> = {}) {
    const onReview = vi.fn()
    show(<EquipmentEditor intent="create" at={at} zone="UTC" onClose={vi.fn()} onReview={onReview} {...props} />)
    const type = screen.getByRole('combobox', { name: 'Typ' })
    fireEvent.change(type, { target: { value: label } })
    fireEvent.blur(type)
    fireEvent.change(screen.getByLabelText('Name *'), { target: { value: 'Probe' } })
    return onReview
  }
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  const enter = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

  it('asks for type and name first', () => {
    create('Laufschuhe')
    const [type, name, usage] = [
      screen.getByRole('combobox', { name: 'Typ' }),
      screen.getByLabelText('Name *'),
      screen.getByLabelText('Bisherige Strecke (km)'),
    ]
    expect(type.compareDocumentPosition(name) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(name.compareDocumentPosition(usage) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(screen.queryByLabelText('Aufbau')).not.toBeInTheDocument()
  })

  it('counts the distance so far towards the goal of shoes', () => {
    const onReview = create('Laufschuhe')
    enter('Bisherige Strecke (km)', '120')
    enter('Zielstrecke (km)', '700')
    save()
    const since = '2024-02-01T13:59:59.999Z'
    expect(onReview.mock.lastCall?.[0]).toMatchObject([
      { kind: 'create', data: { identity: { typeKey: 'shoes.running' } } },
      { kind: 'opening', data: { balances: { distance_m: 120_000 } } },
      {
        kind: 'service',
        target: { kind: 'gear', localRef: 'equipment' },
        data: {
          service: {
            task: {
              name: 'Zielstrecke',
              oneOff: true,
              start: since,
              conditions: [{ metric: 'distance_m', limit: 700_000 }],
            },
          },
        },
      },
      { kind: 'share', at, data: { since, balances: { distance_m: 120_000 } } },
    ])
  })

  it('plans the inspections of a rope', () => {
    const onReview = create('Kletterseil')
    enter('Bisherige Einsätze', '4')
    enter('Prüfen alle (Tage)', '90')
    save()
    expect(onReview.mock.lastCall?.[0]).toMatchObject([
      { kind: 'create' },
      { kind: 'opening', data: { balances: { activity_count: 4 } } },
      {
        kind: 'service',
        data: { service: { task: { start: at, conditions: [{ metric: 'elapsed_days', limit: 90 }] } } },
      },
    ])
  })

  it('offers the matching template, one from another bike and the parts list only on request', () => {
    const onReview = create('Rennrad', { equipment: [row] })
    expect(screen.queryByText('Teile')).not.toBeInTheDocument()
    const assembly = screen.getByLabelText('Aufbau')
    expect([...assembly.querySelectorAll('option')].map(option => option.textContent)).toEqual([
      'Ohne Teile anlegen',
      'Vorlage „Fahrrad“ anwenden',
      'Vorlage aus vorhandenem Rad erstellen',
      'Teile jetzt eintragen',
    ])
    fireEvent.change(assembly, { target: { value: 'parts' } })
    expect(screen.getByText('Teile')).toBeInTheDocument()
    fireEvent.change(assembly, { target: { value: 'template:bike' } })
    save()
    expect(onReview.mock.lastCall?.[1]).toMatchObject({ followUp: { kind: 'template', key: 'bike' } })
  })
})

it('keeps an initial remote in storage until its side is chosen even when a personal slot looks like a side', () => {
  const componentType = 'bike.handlebar_remote'
  const key = 'handlebar_remote_left'
  const template = { key: 'personal.bike', labels: { de: 'Rad' }, gearType: 'bike', slots: [{ key, componentType }] }
  const part = { name: 'Hebel', type: componentType, slot_key: key } as GearComponent
  const { changes, context } = equipmentCreateChanges({ name: 'Rad', type: 'bike', components: [part] }, [], time, {
    ...schema,
    templates: [template],
  })
  expect(changes.map(item => item.kind)).toEqual(['create', 'create'])
  expect(context.storedParts).toEqual(['Hebel'])
})
