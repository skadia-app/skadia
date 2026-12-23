import { describe, expect, it } from 'vitest'
import type { RotationView, WorkshopChange, WorkshopIdentityInput, WorkshopRow } from '@/api/workshop'
import { fakeRow } from '@/test/workshopFakeServer'
import { isOlderRevision, mergedRotation, oldestRevision, OutdatedDraft, rebaseChanges } from './rebase'

const row = (identity: Partial<WorkshopIdentityInput>, overrides: Partial<WorkshopRow> = {}): WorkshopRow => {
  const plain = fakeRow('part', 'wheel', 'Wheel', 'bike.wheel')
  return { ...plain, ...overrides, identity: { ...plain.identity!, ...identity } }
}
const edit = (identity: Partial<WorkshopIdentityInput>): WorkshopChange<object> => ({
  kind: 'edit',
  target: { kind: 'part', id: 'wheel' },
  at: '2026-05-01T08:00:00Z',
  data: { identity: { name: 'Wheel', typeKey: 'bike.wheel', ...identity } },
})
/** What is sent after the entry was changed from `seen` to `mine` here and to `saved` elsewhere. */
function rebased(
  seen: Partial<WorkshopIdentityInput>,
  mine: Partial<WorkshopIdentityInput>,
  saved: Partial<WorkshopIdentityInput>,
) {
  const [change] = rebaseChanges(
    [edit(mine)],
    { revision: '1', rows: [row(seen)] },
    { revision: '2', rows: [row(saved)] },
  )
  return (change.data as { identity: WorkshopIdentityInput }).identity
}

describe('rebaseChanges', () => {
  it('keeps what was saved elsewhere and applies only what the user changed', () => {
    expect(
      rebased(
        { notes: 'old', brand: 'A', attributes: { width: 25, holes: 28 } },
        { notes: 'old', brand: 'B', attributes: { width: 30, holes: 28 } },
        { notes: 'new', brand: 'A', model: 'M', attributes: { width: 25, holes: 32, depth: 40 } },
      ),
    ).toEqual({
      name: 'Wheel',
      typeKey: 'bike.wheel',
      notes: 'new',
      brand: 'B',
      model: 'M',
      attributes: { width: 30, holes: 32, depth: 40 },
    })
  })

  it('takes the entry of the user where both sides changed the same field', () => {
    expect(rebased({ notes: 'old' }, { notes: 'mine' }, { notes: 'theirs' }).notes).toBe('mine')
  })

  it('removes a field the user cleared and does not bring back one cleared elsewhere', () => {
    const next = rebased(
      { notes: 'old', brand: 'A', attributes: { width: 25, holes: 28 } },
      { brand: 'A', attributes: { holes: 28 } },
      { notes: 'old', attributes: { width: 25 } },
    )
    expect(next.notes).toBeUndefined()
    expect(next.brand).toBeUndefined()
    expect(next.attributes).toEqual({})
  })

  it('merges the sub-fields of a group, but never a number with a unit from the other side', () => {
    const attributes = (reach: number, stack: number, width: object) => ({
      attributes: { size: { reach, stack }, width },
    })
    expect(
      rebased(
        attributes(400, 600, { value: 25, unit: 'mm' }),
        attributes(410, 600, { value: 30, unit: 'mm' }),
        attributes(400, 620, { value: 1, unit: 'in' }),
      ).attributes,
    ).toEqual({ size: { reach: 410, stack: 620 }, width: { value: 30, unit: 'mm' } })
  })

  it('merges own fields and links one by one', () => {
    const field = (key: string, value: string) => ({ key, label: key, value })
    const next = rebased(
      { freeFields: [field('a', '1'), field('b', '1')], links: [{ url: 'https://example.org/a' }] },
      { freeFields: [field('a', '2'), field('b', '1'), field('mine', '1')], links: [] },
      {
        freeFields: [field('a', '1'), field('theirs', '1')],
        links: [{ url: 'https://example.org/a' }, { url: 'https://example.org/b' }],
      },
    )
    expect(next.freeFields).toEqual([field('a', '2'), field('theirs', '1'), field('mine', '1')])
    expect(next.links).toEqual([{ url: 'https://example.org/b' }])
  })

  it('refuses a draft that no longer fits the entry', () => {
    const base = { revision: '1', rows: [row({ attributes: { width: 25 } })] }
    const mine = [edit({ attributes: { width: 30 } })]
    for (const rows of [[], [row({}, { review: 'converted' })], [row({ typeKey: 'bike.tire' })]])
      expect(() => rebaseChanges(mine, base, { revision: '2', rows })).toThrow(OutdatedDraft)
    // Other fields do not depend on the type.
    const [change] = rebaseChanges([edit({ brand: 'B', attributes: { width: 25 } })], base, {
      revision: '2',
      rows: [row({ typeKey: 'bike.tire' })],
    })
    expect(change.data).toMatchObject({ identity: { typeKey: 'bike.tire', brand: 'B' } })
  })

  it('leaves changes alone that name only what happens, and corrections of one recorded change', () => {
    const state = { kind: 'status', target: { kind: 'part', id: 'gone' }, at: '2026-05-01T08:00:00Z', data: {} }
    const correction = { ...edit({ brand: 'B' }), supersedes: 'operation' }
    const none = { revision: '1', rows: [] }
    expect(rebaseChanges([state, correction], none, none)).toEqual([state, correction])
  })

  it('merges the settings of a rotation', () => {
    const group = (settings: Partial<RotationView>) =>
      ({ id: 'g', gearId: 'bike', position: 'chain', memberIds: ['a', 'b'], ...settings }) as RotationView
    const base = group({ order: ['a', 'b'], interval: { metric: 'distance_m', limit: 100 } })
    const mine = group({ memberIds: ['a', 'b', 'mine'], order: ['b', 'a', 'mine'], interval: base.interval })
    const saved = group({ memberIds: ['b', 'theirs'], order: ['b', 'theirs'], name: 'Winter' })
    const next = mergedRotation(base, mine, saved)
    expect(next).toMatchObject({ name: 'Winter', memberIds: ['b', 'theirs', 'mine'], order: ['b', 'mine', 'theirs'] })
    expect(next.interval).toBeUndefined()
    const [change] = rebaseChanges(
      [
        {
          kind: 'rotation',
          target: { kind: 'gear', id: 'bike' },
          at: '',
          data: { rotation: { kind: 'set', group: mine } },
        },
      ],
      { revision: '1', rows: [], rotations: [base] },
      { revision: '2', rows: [], rotations: [saved] },
    )
    expect(change.data).toEqual({ rotation: { kind: 'set', group: next } })
  })
})

it('compares revisions as whole numbers', () => {
  expect(isOlderRevision('9', '10')).toBe(true)
  expect(isOlderRevision('10', '9')).toBe(false)
  expect(isOlderRevision('10', '10')).toBe(false)
  expect(oldestRevision('10', undefined, '9', '11')).toBe('9')
})
