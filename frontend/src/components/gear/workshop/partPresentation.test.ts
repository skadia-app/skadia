import { expect, it } from 'vitest'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import {
  equipmentTypeLabel,
  partPositionLabel,
  recordedTypeLabel,
  slotLabel,
  operationKindLabel,
  statusLabel,
} from './partPresentation'

const schema = {
  gearTypes: [],
  componentTypes: [{ key: 'bike.chain', labelDe: 'Kette', labels: { de: 'Kette', en: 'Chain' } }],
  templates: [
    {
      key: 'bike',
      gearType: 'bike',
      labels: { de: 'Fahrrad' },
      slots: [{ key: 'chain', componentType: 'bike.chain' }],
    },
  ],
} as unknown as EffectiveGearSchema

it('names a position from any catalog template when the equipment has no template with it', () => {
  expect(partPositionLabel('chain', undefined, 'en', schema)).toBe('Chain')
  expect(
    partPositionLabel('chain', { slots: [{ key: 'chain', labels: { en: 'Drive chain' } }] } as never, 'en', schema),
  ).toBe('Drive chain')
  // Only an unknown key stays as it is.
  expect(partPositionLabel('mystery', undefined, 'en', schema)).toBe('mystery')
  expect(partPositionLabel('chain', undefined, 'en')).toBe('chain')
  // A position on an assembly is named by the assembly's layout instead of its raw key.
  expect(partPositionLabel('rotor_rear', undefined, 'en', gearSchema as never)).toBe('Brake rotor, rear')
})

it('names the position on a mounted assembly by where the assembly sits', () => {
  const slot = gearSchema.templates?.find(item => item.key === 'bike.wheel')?.slots.find(item => item.key === 'rotor')
  if (!slot) throw new Error('the wheel has no rotor position')
  expect(slotLabel(gearSchema as never, slot, 'de', 'wheel_front')).toBe('Bremsscheibe vorne')
  // The same wheel in storage has no side.
  expect(slotLabel(gearSchema as never, slot, 'de')).toBe('Bremsscheibe')
})

it('shows a typed position as it is and an unknown code as plain text', () => {
  expect(partPositionLabel('Unter dem Sattel', undefined, 'de', gearSchema as never)).toBe('Unter dem Sattel')
  expect(partPositionLabel('frame_mount_7', undefined, 'de', gearSchema as never)).toBe('Unbekannte Position')
})

it('names states and operations of a newer server as unknown instead of showing their keys', () => {
  expect(statusLabel('mounted')).toBe('workshop.parts.status.mounted')
  expect(statusLabel('toString')).toBe('gearPages.status.unknown')
  expect(operationKindLabel('move')).toEqual(['workshop.changes.kinds.move', 'workshop.changes.kinds.other'])
})

it('names the type of equipment without ever showing its key', () => {
  const label = (typeKey: string, identity?: object) => equipmentTypeLabel(schema, { typeKey, identity } as never, 'de')
  expect(label('bike.chain')).toBe('Kette')
  expect(label('bike.imaginary', { labelDe: 'Eigener Typ' })).toBe('Eigener Typ')
  expect(label('bike.imaginary')).toBe('Unbekannter Typ')
})

it('keeps the recorded text of an unknown type where it is corrected', () => {
  const label = (kind: string, typeKey: string) =>
    recordedTypeLabel(schema, { target: { kind, id: 'item' }, typeKey } as never, 'en')
  expect(label('gear', 'bike.chain')).toBe('Chain')
  expect(label('gear', 'bike.imaginary')).toBe('bike.imaginary')
  expect(label('part', 'drive chain')).toBe('drive chain')
})

it('names stored bike positions in the parts timeline while preserving an applied label', () => {
  expect(partPositionLabel('shift_lever', undefined, 'en', gearSchema)).toBe('Shift lever')
  const template = {
    key: 'bike',
    labels: { de: 'Fahrrad', en: 'Bike' },
    slots: [
      { key: 'shift_lever', componentType: 'bike.shift_lever', labels: { de: 'Linker Griff', en: 'Left control' } },
    ],
  }
  expect(partPositionLabel('shift_lever', template, 'en', gearSchema)).toBe('Left control')
})
