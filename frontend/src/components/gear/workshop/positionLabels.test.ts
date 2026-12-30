import { expect, it } from 'vitest'
import { gearSchema } from '@/lib/generatedGearSchema'
import { positionLabels } from './positionLabels'
import { knownPositionLabel } from './partPresentation'

it('names stored bike positions without treating arbitrary technical keys as positions', () => {
  const label = positionLabels([], gearSchema, 'de')
  expect(['crank_arms', 'shift_lever', 'bottom_bracket'].map(label)).toEqual([
    'Kurbelgarnitur',
    'Schalthebel',
    'Tretlager',
  ])
  expect(['crank_arm_left', 'crank_arm_right'].map(label)).toEqual(['Kurbelarm links', 'Kurbelarm rechts'])
  expect(label('frame_mount_7')).toBe('Unbekannte Position')
  expect(label('Unter dem Sattel')).toBe('Unter dem Sattel')
})

it('prefers a recorded assembly position over catalog slots and free position names', () => {
  const template = {
    key: 'bike',
    labels: { de: 'Fahrrad', en: 'Bike' },
    slots: [
      {
        key: 'wheel',
        componentType: 'bike.wheel',
        template: 'bike.wheel',
        labels: { de: 'Laufrad', en: 'Wheel' },
        projects: { tire: 'shift_lever', hub: 'chain' },
      },
    ],
  }
  const target = { kind: 'gear', id: 'bike' }
  const label = positionLabels([{ target, definition: { target, typeKey: 'bike', template } }], gearSchema, 'en')
  expect(label('shift_lever')).toBe('Wheel · Tire')
  expect(label('chain')).toBe('Wheel · Hub')
})

it.each([
  ['de', 'Schaltung links', 'Schaltung rechts'],
  ['en', 'Left shifter', 'Right shifter'],
  ['es', 'Mando izquierdo', 'Mando derecho'],
  ['fr', 'Commande gauche', 'Commande droite'],
  ['it', 'Comando sinistro', 'Comando destro'],
] as const)('names the standard sides without a catalog in %s', (language, left, right) => {
  expect(knownPositionLabel('shift_lever_left', undefined, language)).toBe(left)
  expect(knownPositionLabel('shift_lever_right', undefined, language)).toBe(right)
})
