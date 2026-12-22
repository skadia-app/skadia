import { describe, expect, it } from 'vitest'
import { changedPositions, inOrder, lastPosition } from './mapLayerPositions'

const layers = (...positions: number[]) => positions.map((sort_order, i) => ({ id: i + 1, sort_order }))

describe('positions of map layers', () => {
  it('lists layers with the same position by their age', () => {
    expect(inOrder([layers(5, 5)[1], layers(5)[0], { id: 3, sort_order: 2 }]).map(l => l.id)).toEqual([3, 1, 2])
  })

  it('puts a new layer after all others', () => {
    expect(lastPosition([])).toBe(0)
    expect(lastPosition(layers(0, 7, 3))).toBe(8)
    expect(lastPosition(layers(2_000_000_000))).toBe(2_000_000_000)
  })

  it('exchanges two neighbours and leaves the others alone', () => {
    const [a, b, c] = layers(10, 20, 30)
    expect(changedPositions([b, a, c])).toEqual([
      { id: 2, sort_order: 10 },
      { id: 1, sort_order: 20 },
    ])
    expect(changedPositions([a, b, c])).toEqual([])
  })

  it('stays within the positions the API accepts', () => {
    const [a, b] = layers(2_000_000_000, 2_000_000_000)
    expect(changedPositions([b, a])).toEqual([{ id: 2, sort_order: 1_999_999_999 }])
  })

  it.each([[[2, 1, 3, 4]], [[1, 3, 2, 4]], [[2, 3, 1, 4]], [[4, 1, 2, 3]]])(
    'gives the layers the order %j, also when they share positions',
    ids => {
      for (const positions of [layers(0, 0, 0, 0), layers(0, 0, 1, 1), layers(1, 2, 3, 4)]) {
        const saved = new Map(
          changedPositions(ids.map(id => positions[id - 1])).map(({ id, sort_order }) => [id, sort_order]),
        )
        const after = positions.map(({ id, sort_order }) => ({ id, sort_order: saved.get(id) ?? sort_order }))
        expect(inOrder(after).map(layer => layer.id)).toEqual(ids)
      }
    },
  )
})
