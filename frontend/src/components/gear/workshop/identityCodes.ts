/**
 * Catalog-wide identity attributes that every part, consumable or piece of
 * equipment may carry besides its type's technical fields: the trade item
 * number (EAN/GTIN) and the manufacturer part number of parts and
 * consumables, the model year of equipment. They live in the identity
 * attributes and follow the same rules as the server.
 */
export const gtinKey = 'gtin'
export const partNumberKey = 'manufacturer_part_number'
export const modelYearKey = 'model_year'
export const identityCodeKeys = [gtinKey, partNumberKey, modelYearKey] as const
export type IdentityCodeKey = (typeof identityCodeKeys)[number]

/** The translation key of each code's label. */
export const identityCodeLabels: Record<IdentityCodeKey, string> = {
  [gtinKey]: 'workshop.identity.gtin',
  [partNumberKey]: 'workshop.identity.partNumber',
  [modelYearKey]: 'workshop.identity.modelYear',
}

export const partNumberMaxLength = 64
export const firstModelYear = 1900

export function isIdentityCodeKey(key: string): key is IdentityCodeKey {
  return (identityCodeKeys as readonly string[]).includes(key)
}

/** The codes a kind of thing carries: parts and consumables are traded items, equipment has a model year. */
export function identityCodesFor(kind: 'part' | 'consumable' | 'equipment'): IdentityCodeKey[] {
  return kind === 'equipment' ? [modelYearKey] : [gtinKey, partNumberKey]
}

/** The newest model year that can be entered: manufacturers present next year's models early. */
export function lastModelYear(now = new Date()) {
  return now.getFullYear() + 1
}

/** True for 8, 12, 13 or 14 digits whose last digit is the GS1 check digit of the others. */
export function validGtin(value: string) {
  if (!/^(\d{8}|\d{12,14})$/.test(value)) return false
  const digits = [...value].map(Number)
  const check = digits.pop()!
  // From the right, the digits before the check digit weigh 3, 1, 3, …
  const sum = digits.reverse().reduce((total, digit, index) => total + digit * (index % 2 ? 1 : 3), 0)
  return (10 - (sum % 10)) % 10 === check
}

function validModelYear(value: number, now = new Date()) {
  return Number.isInteger(value) && value >= firstModelYear && value <= lastModelYear(now)
}

/** The problem of one entered code, or undefined when it may be saved. Empty values are fine: they clear the code. */
export function identityCodeProblem(key: IdentityCodeKey, value: unknown, now = new Date()) {
  if (value == null || value === '') return undefined
  switch (key) {
    case gtinKey:
      return typeof value === 'string' && validGtin(value) ? undefined : 'gtin'
    case partNumberKey:
      return typeof value === 'string' && value.trim() && value.length <= partNumberMaxLength ? undefined : 'partNumber'
    case modelYearKey:
      return typeof value === 'number' && validModelYear(value, now) ? undefined : 'modelYear'
  }
}

/** The attributes with one code set to the entered text; an empty text removes it. */
export function withIdentityCode(attributes: Record<string, unknown>, key: IdentityCodeKey, text: string) {
  const next = { ...attributes }
  const value = key === partNumberKey ? text : text.trim()
  if (!value.trim()) delete next[key]
  else if (key === modelYearKey) next[key] = /^\d+$/.test(value) ? Number(value) : value
  else next[key] = value
  return next
}

/** The entered text of a stored code. */
export function identityCodeText(attributes: Record<string, unknown> | null | undefined, key: IdentityCodeKey) {
  const value = attributes?.[key]
  return typeof value === 'string' || typeof value === 'number' ? String(value) : ''
}

/** The model year stored in identity attributes, if any. */
function modelYearOf(attributes: Record<string, unknown> | null | undefined) {
  const value = attributes?.[modelYearKey]
  return typeof value === 'number' && Number.isInteger(value) ? value : undefined
}

export interface BrandModel {
  brand?: string | null
  model?: string | null
  attributes?: Record<string, unknown> | null
  identity?: { brand?: string; model?: string; attributes?: Record<string, unknown> } | null
}

/**
 * Brand and model as one name with the model year in brackets, such as
 * "Trailmaker Ridge (2020)"; the year alone when neither is known.
 * Undefined when there is nothing to name. `beside` is a name shown next to
 * it: a brand or model that name already has is not repeated.
 */
export function brandModelName(item: BrandModel, beside = '') {
  const brand = item.identity ? item.identity.brand : item.brand
  const model = item.identity ? item.identity.model : item.model
  const year = modelYearOf(item.identity?.attributes ?? item.attributes)
  const name = [brand, model]
    .map(part => part?.trim())
    .filter(part => part && !beside.toLocaleLowerCase().includes(part.toLocaleLowerCase()))
    .join(' ')
  if (year === undefined || beside.includes(String(year))) return name || undefined
  return name ? `${name} (${year})` : String(year)
}
