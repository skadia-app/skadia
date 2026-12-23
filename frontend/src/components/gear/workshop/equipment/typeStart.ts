import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearTypeAppliesToTarget, offered, holdsParts } from '@/lib/gearSchemaHelpers'
import type { EquipmentFirstTask } from './equipmentTypes'

/** The usage and the first task that matter most for a kind of equipment. */
export interface EquipmentFocus {
  key: 'shoes' | 'rope'
  usage: 'distance_m' | 'activity_count'
  task: Pick<EquipmentFirstTask, 'metric' | 'oneOff'>
}

const focuses: Readonly<Record<string, EquipmentFocus>> = {
  shoes: { key: 'shoes', usage: 'distance_m', task: { metric: 'distance_m', oneOff: true } },
  'climb.rope': { key: 'rope', usage: 'activity_count', task: { metric: 'elapsed_days' } },
}

/** What new equipment of a type starts with: usage and a goal, or a layout for its parts. */
export function equipmentStart(schema: EffectiveGearSchema, typeKey: string) {
  const type = schema.gearTypes.find(item => item.key === typeKey)
  const takesParts = !!type && holdsParts(type.defaultAssignmentRoleKey)
  const base = Object.keys(focuses).find(key => gearTypeAppliesToTarget(schema, key, typeKey))
  return {
    bike: type?.scope === 'bike',
    focus: base ? focuses[base] : undefined,
    templates: takesParts
      ? offered(schema.templates).filter(
          template => template.gearType && gearTypeAppliesToTarget(schema, template.gearType, typeKey),
        )
      : [],
    partsList: takesParts && !!type.slots?.length,
  }
}
