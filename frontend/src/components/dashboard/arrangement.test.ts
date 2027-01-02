import { describe, expect, it } from 'vitest'
import { arrange } from './arrangement'

const of = (picture: boolean, health: boolean, open: boolean, recent = true) => {
  const { latest, side, sideGoesOn, below } = arrange({ picture, health, open, recent })
  return [latest, `${side.join(' ')}${sideGoesOn ? ' …' : ''}`, below.map(part => part.join(' ')).join(', ')]
}

describe('arrange', () => {
  it.each([
    ['picture and health', of(true, true, true), [2, 'readiness hrv weight', 'training 1, recent 1, open 1']],
    ['without open tasks', of(true, true, false), [2, 'readiness hrv weight', 'training 1, recent 2']],
    ['without health', of(true, false, true), [2, 'training open weight …', 'recent 2']],
    ['without a picture', of(false, true, true), [2, 'readiness hrv weight open …', 'training 1, recent 1']],
    ['with open tasks only', of(false, false, true), [2, 'open weight …', 'training 1, recent 1']],
    ['with none of them', of(false, false, false), [3, '', 'training 1, recent 2, weight 1']],
  ])('%s', (_, arranged, expected) => expect(arranged).toEqual(expected))

  it.each([
    [of(true, true, true, false), 'training 2, open 1'],
    [of(true, true, false, false), 'training 3'],
    [of(true, false, true, false), ''],
    [of(false, true, true, false), 'training 2'],
    [of(false, false, false, false), 'training 3, weight 1'],
  ])('fills the row if there are no further activities', ([, , below], expected) => expect(below).toBe(expected))
})
