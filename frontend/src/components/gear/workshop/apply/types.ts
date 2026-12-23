import type {
  WorkshopIdentityInput,
  WorkshopOperation,
  WorkshopRef,
  WorkshopRow,
  TaskDefinition,
  SeriesDefinition,
  ServiceSeries,
} from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { SupportedLanguage } from '@/i18n/languages'
import type { Slot, Template } from '../catalog/model'
import type { TaskCondition } from '@/lib/generatedGearSchema'

/** A maintenance rule as the catalog or a recorded task states it. */
export type Rule = Pick<TaskDefinition, 'name' | 'key' | 'warningPercent'> & { conditions?: TaskCondition[] }
/** A measurement series as the catalog or a record states it; only a recorded one has an id. */
export type Series = SeriesDefinition & Partial<Pick<ServiceSeries, 'id' | 'operationId'>>
interface Context {
  at: string
  zone: string
  schema: EffectiveGearSchema
  language: SupportedLanguage
  operations?: readonly WorkshopOperation[]
}
export interface TransferInput extends Context {
  identity: WorkshopIdentityInput
  target: WorkshopRef
  existing?: WorkshopRow
  source?: WorkshopRow
  slot?: Slot
  slotTemplate?: Template
  template?: Template
  copyIntervals?: boolean
}
export interface Decisions {
  sourceFields?: string[]
  priorTasks?: boolean
  templateFields?: boolean
  templateTasks?: boolean
  measurements?: boolean
  typeTasks?: boolean
  choices?: Record<string, string>
  links?: Record<string, string>
  matches?: Record<string, string>
  /** Replacements of recorded rules, named by `confirmationOf`. */
  confirmed?: string[]
  /** The local day a new task was last done, by decision; it counts from there. */
  lastDone?: Record<string, string>
}
export interface PickSlot {
  mode?: 'keep' | 'new' | 'existing' | 'skip' | 'store'
  name?: string
  id?: string
  store?: boolean
  attributes?: Record<string, unknown>
  decisions?: Decisions
  volume?: string
  unit?: string
  closed?: boolean
}
export type Picks = Record<string, PickSlot>
export interface Application extends Context {
  inventory: readonly WorkshopRow[]
  template: Template
  target?: WorkshopRow
  rootType?: string
  /** The target was just created without parts, so its positions start as for new equipment. */
  fresh?: boolean
}
