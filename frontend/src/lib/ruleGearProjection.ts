import { RULE_FIELDS } from './ruleCatalog.generated'

export const GEAR_RULE_CONDITION_FIELDS = RULE_FIELDS.filter(field => field.category === 'gear')
export const GEAR_RULE_CONDITION_CATEGORY = {
  key: 'gear',
  label: 'Gear',
  fields: GEAR_RULE_CONDITION_FIELDS,
}
