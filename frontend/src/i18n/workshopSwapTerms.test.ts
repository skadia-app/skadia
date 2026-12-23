// The workshop names swapping a part with one word in each language: the part
// action, the rotation row and the set swap all use it.
import { describe, expect, it } from 'vitest'
import { resources } from './resources'

type Tree = { [key: string]: string | Tree }

function value(tree: Tree, path: string): string {
  let node: string | Tree | undefined = tree
  for (const part of path.split('.')) {
    if (!node || typeof node === 'string') return ''
    node = node[part]
  }
  return typeof node === 'string' ? node : ''
}

describe('workshop swap wording', () => {
  for (const [language, resource] of Object.entries(resources)) {
    it(`uses the swap action's word in ${language}`, () => {
      const tree = resource as unknown as Tree
      const swap = value(tree, 'workshop.parts.actions.swap')
      expect(swap).not.toBe('')
      expect(value(tree, 'workshop.rotation.replace')).toBe(swap)
      expect(value(tree, 'workshop.editor.replaceSet').toLowerCase()).toContain(swap.toLowerCase())
      expect(value(tree, 'workshop.editor.errors.replaceSet')).toContain(value(tree, 'workshop.editor.replaceSet'))
    })

    it(`names exchanging the positions of two mounted parts alike in ${language}`, () => {
      const tree = resource as unknown as Tree
      const exchange = value(tree, 'workshop.editor.exchange')
      expect(exchange).not.toBe('')
      expect(value(tree, 'workshop.editor.mountedSwap').toLowerCase()).toContain(exchange.toLowerCase())
      expect(value(tree, 'workshop.editor.mountedSwapCount').toLowerCase()).toContain(exchange.toLowerCase())
    })
  }
})
