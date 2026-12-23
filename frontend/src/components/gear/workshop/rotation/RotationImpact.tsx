import { useTranslation } from 'react-i18next'
import type { WorkshopChange, WorkshopOperation, RotationInterval, RotationView } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { partPositionLabel } from '../partPresentation'
import { enrolMember, limitStatus, rotationEligiblePart } from './rotationModel'
import type { RotationImpactProps, RotationMutation } from './types'
import { primaryClass } from '../controls'
import { legacyPointLabel } from '../review/legacyPoints'

type RotationEffect = Exclude<RotationMutation, { kind: 'dismiss' }>

function rotationEffect(operation: WorkshopOperation): RotationEffect | undefined {
  const effect = operation.data?.rotation as RotationEffect | undefined
  if (operation.kind !== 'rotation' || !effect?.group) return undefined
  if (effect.kind === 'dissolve' || effect.kind === 'set' || effect.kind === 'create') return effect
  return undefined
}

export function RotationImpact({
  operations,
  rotations = [],
  inventory = [],
  references,
  names: sent,
  onEnroll,
}: RotationImpactProps) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const groupLabel = (group: { name?: string; position?: string }) =>
    group.name || partPositionLabel(group.position, undefined, language, schema)
  const groups = new Map(rotations.map(group => [group.id, group]))
  const names = new Map(inventory.map(part => [part.target.id, part.name]))
  const partName = (id: string) => names.get(id) ?? sent?.[id]?.name ?? t('workshop.parts.unnamedPart')
  const lines =
    operations?.flatMap(operation => {
      const effect = rotationEffect(operation)
      return effect ? [{ id: operation.id, effect }] : []
    }) ?? []
  const enrollment = onEnroll ? enrollmentMoves(operations ?? [], rotations, inventory, schema, references) : []

  function intervalLabel(value: RotationInterval | undefined) {
    return value
      ? t('workshop.rotation.every', { limit: formatUsageMetric(value.metric, value.limit, units) })
      : t('workshop.rotation.noLimit')
  }
  function impactStatus(before: RotationView | undefined, interval: RotationInterval | undefined) {
    if (!before?.activePartId || before.paused || !interval) return undefined
    const use = before.rows.find(row => row.partId === before.activePartId)?.installUsage?.[interval.metric]
    const left = use && interval.limit - use.minimum
    // An incomplete reading only settles that the limit is reached, not how much is left.
    return limitStatus(interval.metric, !use?.complete && (left ?? 1) > 0 ? undefined : left, units, t)
  }
  const dismissed =
    operations?.flatMap(operation => {
      const mutation = operation.kind === 'rotation' ? (operation.data?.rotation as RotationMutation) : undefined
      return mutation?.kind === 'dismiss' ? [{ id: operation.id, code: mutation.point.code }] : []
    }) ?? []
  if (!lines.length && !enrollment.length && !dismissed.length) return null

  return (
    <section
      className="space-y-2 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-800"
      aria-label={t('workshop.rotation.impact')}
    >
      <h3 className="font-semibold">{t('workshop.rotation.impact')}</h3>
      {dismissed.map(({ id, code }) => (
        <div key={id}>
          <p>{t('workshop.review.rotation.dismissed', { point: legacyPointLabel(code, t) })}</p>
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('workshop.review.rotation.dismissEffect')}
          </p>
        </div>
      ))}
      {lines.map(({ id, effect }) => {
        const before = groups.get(effect.group.id)
        const title = before ? groupLabel(before) : effect.kind !== 'dissolve' ? groupLabel(effect.group) : undefined
        if (effect.kind === 'dissolve') {
          return (
            <div key={id}>
              <p>{title ? `${title} · ${t('workshop.rotation.dissolve')}` : t('workshop.rotation.dissolve')}</p>
              <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.dissolveEffect')}</p>
            </div>
          )
        }
        const after = effect.group
        const added = (after.memberIds ?? []).filter(member => !before?.memberIds.includes(member))
        const removed = before?.memberIds.filter(member => !after.memberIds?.includes(member)) ?? []
        const intervalChanged =
          before?.interval?.metric !== after.interval?.metric || before?.interval?.limit !== after.interval?.limit
        const status = intervalChanged && impactStatus(before, after.interval)
        const orderChanged = (after.order ?? []).join(',') !== (before?.order ?? []).join(',')
        return (
          <dl key={id} className="space-y-1">
            <div>
              <dt className="font-medium">{title}</dt>
              {effect.kind === 'create' && <dd>{t('workshop.rotation.create')}</dd>}
            </div>
            {(intervalChanged || effect.kind === 'create') && (
              <div>
                <dt className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.interval')}</dt>
                <dd>
                  {before
                    ? t('workshop.rotation.sequence', {
                        from: intervalLabel(before.interval),
                        to: intervalLabel(after.interval),
                      })
                    : intervalLabel(after.interval)}
                </dd>
              </div>
            )}
            {status && (
              <div>
                <dt className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t('workshop.rotation.currentStint')}
                </dt>
                <dd>{status}</dd>
              </div>
            )}
            {!!added.length && (
              <div>
                <dt className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t('workshop.rotation.addedMembers')}
                </dt>
                <dd>{added.map(partName).join(', ')}</dd>
              </div>
            )}
            {!!removed.length && (
              <div>
                <dt className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t('workshop.rotation.removedMembers')}
                </dt>
                <dd>{removed.map(partName).join(', ')}</dd>
              </div>
            )}
            {orderChanged && (
              <div>
                <dt className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.order')}</dt>
                <dd>
                  {after.order?.length ? after.order.map(partName).join(' → ') : t('workshop.rotation.automaticOrder')}
                </dd>
              </div>
            )}
          </dl>
        )
      })}
      {enrollment.map(({ group, partId, label, change }) => {
        const name = label ?? partName(partId)
        // Mounting an outsider at an active rotation's position pauses it until the new part joins.
        const pauses = !!group.activePartId && !group.paused
        return (
          <div
            key={`${group.id}/${partId}`}
            className="space-y-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
          >
            <p>
              {t(pauses ? 'workshop.rotation.enrollPauses' : 'workshop.rotation.enrollHint', {
                name,
                group: groupLabel(group),
              })}
            </p>
            <button type="button" className={primaryClass} onClick={() => onEnroll?.(change)}>
              {t('workshop.rotation.enrollIncoming', { name, group: groupLabel(group) })}
            </button>
          </div>
        )
      })}
    </section>
  )
}

function enrollmentMoves(
  operations: readonly WorkshopOperation[],
  rotations: readonly RotationView[],
  inventory: NonNullable<RotationImpactProps['inventory']>,
  schema: ReturnType<typeof useGearSchema>,
  references: RotationImpactProps['references'],
) {
  const byPosition = new Map(rotations.map(group => [JSON.stringify([group.gearId, group.position]), group]))
  const parts = new Map(inventory.map(row => [row.target.id, row]))
  const localRefs = new Map(Object.entries(references ?? {}).map(([ref, target]) => [target.id, ref]))
  const created = new Map(
    operations.flatMap(operation => {
      const identity = operation.data?.identity
      if (operation.kind !== 'create' || operation.target.kind !== 'part' || !identity) return []
      return [
        [
          operation.target.id,
          { target: operation.target, name: identity.name, typeKey: identity.typeKey, identity },
        ] as const,
      ]
    }),
  )
  const changing = new Set(
    operations
      .map(rotationEffect)
      .filter(effect => effect !== undefined)
      .map(effect => effect.group.id),
  )
  const suggestions = new Map<
    string,
    { group: RotationView; partId: string; label?: string; change: WorkshopChange<object> }
  >()
  // Preview may contain several movements at a position. Only the last incoming
  // part that still occupies it at the end of the preview can be enrolled.
  const mounted = new Map<string, string>()
  const partPosition = new Map<string, string>()
  for (const op of operations) {
    for (const move of op.data?.moves ?? []) {
      const previous = partPosition.get(move.partId)
      if (previous && mounted.get(previous) === move.partId) mounted.delete(previous)
      if (!move.gearId || !move.slot) continue
      const key = JSON.stringify([move.gearId, move.slot])
      partPosition.set(move.partId, key)
      mounted.set(key, move.partId)
    }
  }
  for (const [position, partId] of mounted) {
    const group = byPosition.get(position)
    const part = parts.get(partId) ?? created.get(partId)
    const memberRef = localRefs.get(partId) ?? partId
    if (
      !group?.partType ||
      !part ||
      changing.has(group.id) ||
      group.memberIds.includes(partId) ||
      !rotationEligiblePart(part, group.partType, schema)
    )
      continue
    suggestions.set(group.id, {
      group,
      partId,
      label: part.name,
      change: enrolMember(group, memberRef),
    })
  }
  return [...suggestions.values()]
}
