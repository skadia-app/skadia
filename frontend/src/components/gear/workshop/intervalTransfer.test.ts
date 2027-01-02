import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { ServiceTask, WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { recurring } from './apply/transfer'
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

  it.each(examples.tasks)('continues a task: $name', example => {
    expect(recurring(example.task as ServiceTask)).toBe(example.recurring)
  })
})
