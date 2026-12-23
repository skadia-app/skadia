import { render } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { type ComponentType, gearSchema } from '@/lib/generatedGearSchema'
import { PartIcon, resolvePartIcon } from './PartIcon'

describe('PartIcon', () => {
  it('resolves every icon declared by the system catalog', () => {
    const systemTypes = gearSchema.componentTypes?.filter(type => type.workshop?.icon) ?? []
    expect(systemTypes).not.toHaveLength(0)
    for (const type of systemTypes) {
      expect(resolvePartIcon(type.key), type.key).toBe(type.workshop?.icon)
    }
  })

  it('prefers the chosen icon, then the closest ancestor with a valid icon', () => {
    const types = new Map<string, Pick<ComponentType, 'parentKey' | 'workshop'>>([
      ['own', { workshop: { icon: 'chain' }, parentKey: 'parent' }],
      ['child', { workshop: { icon: 'constructor' }, parentKey: 'parent' }],
      ['parent', { workshop: { icon: 'tire' }, parentKey: 'bike.wheel' }],
      ['system-child', { parentKey: 'bike.wheel' }],
    ])

    expect(resolvePartIcon('own', types)).toBe('chain')
    expect(resolvePartIcon('child', types)).toBe('tire')
    expect(resolvePartIcon('system-child', types)).toBe('wheel')
  })

  it('uses the neutral symbol for absent types and parent cycles', () => {
    const types = new Map([
      ['one', { parentKey: 'two' }],
      ['two', { parentKey: 'one' }],
    ])
    expect(resolvePartIcon('one', types)).toBeUndefined()
    expect(resolvePartIcon('unknown', types)).toBeUndefined()
    const { container, rerender } = render(<PartIcon />)
    const neutral = container.innerHTML
    rerender(<PartIcon typeKey="one" types={types} />)
    expect(container.innerHTML).toBe(neutral)
  })

  it('renders a decorative icon that inherits the text color', () => {
    const { container } = render(<PartIcon icon="skin" size={18} />)
    const icon = container.querySelector('svg')
    expect(icon).toHaveAttribute('aria-hidden', 'true')
    expect(icon).toHaveAttribute('focusable', 'false')
    expect(icon).toHaveAttribute('stroke', 'currentColor')
    expect(icon).toHaveAttribute('width', '18')
  })
})
