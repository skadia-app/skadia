import type {
  RotationGroup,
  RotationView,
  WorkshopChange,
  WorkshopIdentityInput,
  WorkshopRow,
  WorkshopTarget,
} from '@/api/workshop'
import { deepEqual } from '@/lib/deepEqual'
import { isEmptyValue, withoutEmptyValues } from '@/lib/emptyValue'
import { isRecord } from '@/lib/isRecord'
import { metadata } from './editor/catalog'
import type { RotationMutation } from './rotation/types'
import { confirmed, lookup } from './rows'

/** The state of the workshop a draft was built from. */
export interface DraftBase {
  revision: string
  rows: readonly WorkshopRow[]
  rotations?: readonly RotationView[]
  /** The instant that stands for "now" in the changes, unless the user chose another time. */
  now?: string
  /** The earlier instant the changes are dated to, none for now: they replace what was recorded then. */
  asOf?: string
  /** The entries were read for another time than that of the changes, so they are compared before anything is sent. */
  rowsOfOtherTime?: boolean
}

type Batch = readonly WorkshopChange<object>[]
type Settings = Omit<RotationGroup, 'createdAt'>

/** An entry was changed elsewhere in a way the draft cannot be applied to; its form has to be opened again. */
export class OutdatedDraft extends Error {
  constructor(readonly target: WorkshopTarget) {
    super('draft no longer fits the current state')
    this.name = 'OutdatedDraft'
  }
}

/** Whether a revision is older than another. Revisions are whole numbers in text form, too long for a number. */
export function isOlderRevision(a: string, b: string) {
  return a.length === b.length ? a < b : a.length < b.length
}

/** The revision a draft carries that was built from several reads: that of the oldest one, never a newer one. */
export function oldestRevision(first: string, ...others: readonly (string | undefined)[]) {
  return others.reduce<string>((oldest, next) => (next && isOlderRevision(next, oldest) ? next : oldest), first)
}

const same = (a: unknown, b: unknown) => (isEmptyValue(a) && isEmptyValue(b)) || deepEqual(a, b)

type Fields = Readonly<Record<string, unknown>>
/** A group of fields; a number with its unit is one value. */
const isFields = (value: unknown): value is Fields => isRecord(value) && !('value' in value)

/** What names an entry of a list whose entries are changed one by one, e.g. an own field or a web page. */
const entryKeys: Partial<Record<string, string>> = { freeFields: 'key', links: 'url' }

/**
 * One value after a change by the user and another one elsewhere. What only one side changed is kept; where both changed
 * the same value, the user's entry counts. The preview shows it beside the saved one.
 */
function merged(base: unknown, mine: unknown, theirs: unknown, key?: string): unknown {
  if (same(mine, base)) return theirs
  if (same(theirs, base) || same(mine, theirs)) return mine
  const entry = key && entryKeys[key]
  if (entry) return mergedEntries(entry, base, mine, theirs)
  // A group one side cleared completely still takes what the other side added to it.
  const sides = [base, mine, theirs].map(side => side ?? {})
  return sides.every(isFields) ? mergedFields(sides[0], sides[1], sides[2]) : mine
}

function mergedFields(base: Fields, mine: Fields, theirs: Fields) {
  const keys = new Set([...Object.keys(theirs), ...Object.keys(mine)])
  return Object.fromEntries(
    [...keys].flatMap(key => {
      const value = merged(base[key], mine[key], theirs[key], key)
      return value === undefined ? [] : [[key, value]]
    }),
  )
}

/** Merges two versions of a list by the name of its entries, in the order saved elsewhere with new entries last. */
function mergedEntries(name: string, base: unknown, mine: unknown, theirs: unknown) {
  const lists = [base, mine, theirs].map(list => (list ?? []) as Fields[])
  const [before, own, other] = lists.map(list => Object.fromEntries(list.map(item => [String(item[name]), item])))
  // Entries of the same name cannot be told apart.
  if (lists.some(list => new Set(list.map(item => item[name])).size !== list.length)) return mine
  return Object.values(mergedFields(before, own, other))
}

function mergedIdentity(base: WorkshopIdentityInput, mine: WorkshopIdentityInput, theirs: WorkshopIdentityInput) {
  // Which fields and layouts an entry can have depends on its type, so a new type and other technical data do not mix.
  const technical = (identity: WorkshopIdentityInput) => [
    identity.typeKey,
    identity.templateKey,
    withoutEmptyValues(identity.attributes ?? {}),
  ]
  const retyped = [mine, theirs].some(identity => identity.typeKey !== base.typeKey)
  if (retyped && [mine, theirs].every(identity => !deepEqual(technical(identity), technical(base)))) return undefined
  return mergedFields({ ...base }, { ...mine }, { ...theirs }) as unknown as WorkshopIdentityInput
}

/** Applies what the user changed in a rotation to its current settings. */
export function mergedRotation(base: RotationGroup, mine: Settings, theirs: RotationGroup): Settings {
  const pick = <T>(before: T, own: T, other: T) => (same(own, before) ? other : own)
  const memberIds = mergedMembers(base.memberIds, mine.memberIds, theirs.memberIds)
  const order = pick(base.order, mine.order, theirs.order)
  return {
    ...mine,
    name: pick(base.name, mine.name, theirs.name),
    interval: pick(base.interval, mine.interval, theirs.interval),
    memberIds,
    order: order?.length
      ? [...order.filter(id => memberIds.includes(id)), ...memberIds.filter(id => !order.includes(id))]
      : undefined,
  }
}

function mergedMembers(base: readonly string[], mine: readonly string[], theirs: readonly string[]) {
  if (same(theirs, base)) return mine
  return [
    ...theirs.filter(id => mine.includes(id) || !base.includes(id)),
    ...mine.filter(id => !theirs.includes(id) && !base.includes(id)),
  ]
}

const identityOf = (change: WorkshopChange<object>) =>
  // A correction replaces one recorded change, which can be replaced only once; it does not touch later ones.
  change.kind === 'edit' && !change.supersedes && change.target.id
    ? (change.data as { identity?: WorkshopIdentityInput }).identity
    : undefined
const rotationOf = (change: WorkshopChange<object>) => {
  const mutation =
    change.kind === 'rotation' && !change.supersedes
      ? (change.data as { rotation?: RotationMutation }).rotation
      : undefined
  return mutation?.kind === 'set' ? mutation.group : undefined
}

/** Whether a batch replaces a complete record, such as all master data of a part, and not only the entered values. */
export function replacesRecords(changes: Batch) {
  return changes.some(change => identityOf(change) || rotationOf(change))
}

/**
 * Carries a batch over to a newer state of the workshop. A change that sends a complete record would undo what was
 * saved in between, so only what the user really changed is applied to the current record. Throws `OutdatedDraft` where
 * that is not possible.
 */
export function rebaseChanges(changes: Batch, base: DraftBase, current: DraftBase): readonly WorkshopChange<object>[] {
  // Rotation settings have no time of their own. Dated before what was saved elsewhere they would have no effect.
  const at = !base.asOf && changes.some(rotationOf) ? { at: new Date().toISOString() } : {}
  return changes.map(change => {
    const lost = () => new OutdatedDraft({ kind: change.target.kind, id: change.target.id ?? '' })
    const identity = identityOf(change)
    if (identity) {
      const [before, now] = [base, current].map(state => lookup(state.rows, change.target))
      if (!before?.identity || !now?.identity || !confirmed(now)) throw lost()
      const next = mergedIdentity(metadata(before), identity, metadata(now))
      if (!next) throw lost()
      return { ...change, ...at, data: { ...change.data, identity: next } }
    }
    const group = rotationOf(change)
    if (group) {
      const [before, now] = [base, current].map(state => state.rotations?.find(item => item.id === group.id))
      if (!before || !now) throw lost()
      return {
        ...change,
        ...at,
        data: { ...change.data, rotation: { kind: 'set', group: mergedRotation(before, group, now) } },
      }
    }
    return { ...change, ...at }
  })
}
