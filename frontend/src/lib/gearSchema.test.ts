import { describe, it, expect } from 'vitest'
import { gearSchema as generatedSchema } from './generatedGearSchema'
import { getActiveSchema } from './gearSchema'

describe('gearSchema barrel exports', () => {
  it('TestGetActiveSchemaIsIdenticalToGenerated', () => {
    expect(getActiveSchema()).toBe(generatedSchema)
  })
})
