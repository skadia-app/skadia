import { expect, it } from 'vitest'
import { workProblem } from './workRules'

it.each([
  ['a refill without an amount', { kind: 'refill', volume: Number.NaN }, {}, 'volume'],
  ['a refill', { kind: 'refill', volume: 30 }, { needsClosure: true }, undefined],
  ['a first fill in an open assembly', { kind: 'initialFill', volume: 90 }, { needsClosure: true }, 'closure'],
  ['a kept fill in an open assembly', { kind: 'keepFill' }, { needsClosure: true }, 'closure'],
  ['more pieces than the set has', { kind: 'partialReplacement', count: 33 }, { setSize: 32 }, 'count'],
  ['half a piece', { kind: 'partialReplacement', count: 0.5 }, { setSize: 32 }, 'count'],
  ['the whole set', { kind: 'partialReplacement', count: 32 }, { setSize: 32 }, 'replaceSet'],
  ['pieces of a set of unknown size', { kind: 'partialReplacement', count: 2 }, {}, 'unknownSize'],
  ['a confirmed part of it', { kind: 'partialReplacement', count: 2, confirmedUnknownSize: true }, {}, undefined],
  ['some pieces', { kind: 'partialReplacement', count: 2 }, { setSize: 32 }, undefined],
] as const)('checks %s', (_, action, known, problem) => {
  expect(workProblem(action, known)).toBe(problem)
})
