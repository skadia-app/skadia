import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { ServiceTask, WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { recurring, sameRule } from './apply/transfer'
import type { Rule } from './apply/types'
import { takesOverIntervals } from './editor/catalog'

// The API applies the same rule to parts that connected programs install.
const examples: {
  parts: {
    name: string
    old: string
    new: string
    lifetime?: Record<string, number>
    tasks?: number
    series?: number
    takesOver: boolean
  }[]
  rules: {
    name: string
    a: Pick<Rule, 'conditions' | 'warningPercent'>
    b: Pick<Rule, 'conditions' | 'warningPercent'>
    same: boolean
  }[]
  tasks: { name: string; task: Partial<ServiceTask>; recurring: boolean }[]
} = JSON.parse(readFileSync('../services/api/internal/workshop/testdata/interval_transfer.json', 'utf8'))

describe('intervals of a replaced part', () => {
  it.each(examples.parts)('$name', example => {
    const source = { typeKey: example.old } as WorkshopRow
    const part = {
      typeKey: example.new,
      lifetime: Object.fromEntries(
        Object.entries(example.lifetime ?? {}).map(([metric, value]) => [metric, { value, certainty: 'known' }]),
      ),
      care: { definitions: Array(example.tasks ?? 0).fill({}), series: Array(example.series ?? 0).fill({}) },
    } as unknown as WorkshopRow
    expect(takesOverIntervals(gearSchema, source, example.new, part)).toBe(example.takesOver)
  })

  it.each(examples.rules)('compares limits: $name', ({ a, b, same }) => {
    const task = { key: 'wax', name: 'Wax' }
    expect(sameRule({ ...task, ...a }, { ...task, ...b })).toBe(same)
  })

  it.each(examples.tasks)('continues a task: $name', example => {
    expect(recurring(example.task as ServiceTask)).toBe(example.recurring)
  })
})
