import { hasNestedChoice } from './types'
import type { WorkshopChange, WorkshopIdentityInput, WorkshopRef, WorkshopRow } from '@/api/workshop'
import { deepEqual } from '@/lib/deepEqual'
import { schemaAttributeDefaults } from '@/lib/gearSchemaHelpers'
import { metadata, takesOverIntervals } from '../editor/catalog'
import { withExplicitRemoteFunctions } from '../editor/remoteValues'
import { transfer } from './transfer'
import type { Application, Node, Picks } from './types'

export function resolveIdentity(
  input: Application,
  picks: Picks,
  node: Node,
  source: WorkshopRow | undefined,
  nodeCount: number,
) {
  const { schema, template } = input
  const { id, existing, slot, mode, pick, title, parent, template: definition } = node
  const typeKey =
    existing?.typeKey ?? slot?.componentType ?? input.rootType ?? template.componentType ?? template.gearType ?? ''
  const gear = !slot && !!template.gearType
  const target: WorkshopRef = existing?.target ?? {
    kind: gear ? 'gear' : 'part',
    localRef: slot ? 'templatePart' + nodeCount : 'templateRoot',
  }
  const current = existing ? metadata(existing) : undefined
  const base = existing
    ? (current?.attributes ?? existing.attributes ?? {})
    : schemaAttributeDefaults(
        gear ? schema.gearTypes : (schema.componentTypes ?? []),
        typeKey,
        gear ? schema.gearAttributeDefaults : schema.componentAttributeDefaults,
      )
  const applyDefinition = !slot || mode !== 'keep' || hasNestedChoice(picks, id) || !!pick.attributes
  const initial: WorkshopIdentityInput = {
    ...current,
    typeKey,
    condition: current?.condition ?? 'new',
    templateKey: applyDefinition ? (definition?.key ?? current?.templateKey) : current?.templateKey,
    name: (existing?.name ?? pick.name ?? title).trim(),
    attributes: { ...base, ...pick.attributes },
  }
  const result = transfer(
    {
      ...input,
      target,
      identity: initial,
      existing,
      mounting: mode === 'existing',
      slot,
      template: definition,
      slotTemplate: parent?.template,
      source: source !== existing ? source : undefined,
      copyIntervals: source !== existing && takesOverIntervals(schema, source, typeKey, existing),
    },
    pick.decisions,
  )
  const identity = { ...initial, attributes: result.attributes }
  return { target, current, base, applyDefinition, initial, result, identity }
}

export function appendIdentityChanges(
  at: string,
  node: Node,
  resolved: ReturnType<typeof resolveIdentity>,
  hasChildren: boolean,
  { changes, after }: { changes: WorkshopChange[]; after: WorkshopChange[] },
) {
  const { existing, template: definition } = node
  const { target, current, base, applyDefinition, identity } = resolved
  if (!existing) {
    changes.push({ kind: 'create', target, at, data: { identity, skipAttributeDefaults: true } })
  } else if (
    identity.templateKey !== current?.templateKey ||
    !deepEqual(withExplicitRemoteFunctions(base), identity.attributes) ||
    (applyDefinition && definition && !deepEqual(existing.identity?.definition.template, definition))
  ) {
    const edit = { kind: 'edit', target, at, data: { identity } }
    // With a previously unconfigured assembly the physical edges can be
    // assigned names before turning on its slot constraints.
    const conditional = new Set(definition?.slots?.flatMap(s => s.when?.map(c => c.ref) ?? []))
    const changed = [...conditional].filter(k => !deepEqual(current?.attributes?.[k], identity.attributes[k]))
    if (hasChildren && definition && !current?.templateKey && !definition.slots?.some(s => s.requiresClosed?.length))
      after.push(edit)
    else if (hasChildren && current?.templateKey && current.templateKey === definition?.key && changed.length) {
      // Make changing conditions optional for the single atomic set of moves.
      // This keeps the outgoing and incoming alternatives valid at their own boundaries.
      const attributes = { ...current.attributes }
      for (const key of changed) delete attributes[key]
      changes.push({ ...edit, data: { identity: { ...current, attributes } } })
      after.push(edit)
    } else changes.push(edit)
  }
}
