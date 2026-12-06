import { describe, expect, it } from 'vitest'
import { EXAMPLE_VALUES, getTypeVariables } from '../libraryLabels'

describe('schema preview examples', () => {
  it('matches backend ShadowFS activity schema tag formatting', () => {
    expect(EXAMPLE_VALUES['{time}']).toBe('1430')
    expect(EXAMPLE_VALUES['{duration_h}']).toBe('0002-00')
    expect(EXAMPLE_VALUES['{country}']).toBe('DE')
  })

  it('offers file format for activity schemas because backend emits it', () => {
    expect(getTypeVariables('activity').map(v => v.key)).toContain('{format}')
    expect(EXAMPLE_VALUES['{format}']).toBe('fit')
  })
})
