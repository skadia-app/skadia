import { useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { RotationGroup, RotationView, WorkshopLegacyConflict, WorkshopRow } from '@/api/workshop'
import { useGearSchema } from '@/lib/gearSchema'
import { linkClass, secondaryClass } from '../controls'
import { mergedRotation } from '../rebase'
import { RotationEditor } from '../rotation/RotationEditor'
import {
  rotationCommand,
  rotationEligiblePart,
  rotationPlace,
  rotationPositions,
  speedChanges,
} from '../rotation/rotationModel'
import { nameOf } from '../rows'
import type { ReviewStart } from './reviewTypes'

/** What the older records say about the rotation a point concerns, as far as it can still be set up that way. */
function rotationDraft(
  { code, rotation }: WorkshopLegacyConflict,
  gear: WorkshopRow,
  group: RotationView | undefined,
  fits: (id: string) => boolean,
): Partial<RotationGroup> {
  const known = group?.memberIds ?? []
  const wanted = group ? (rotation?.partId ? [rotation.partId] : []) : (rotation?.memberIds ?? [])
  const memberIds = [...known, ...wanted.filter(id => !known.includes(id) && fits(id))]
  const order = code === 'rotation_order_unresolved' ? memberIds : group?.order
  return {
    gearId: gear.target.id,
    name: group?.name ?? rotation?.name,
    interval: group ? group.interval : rotation?.interval,
    memberIds,
    order: order?.length ? [...order, ...memberIds.filter(id => !order.includes(id))] : undefined,
  }
}

/** Codes a mounting settles: they are about which chain was on, not about the settings of the rotation. */
const mountingCodes = new Set(['rotation_conflict', 'rotation_history_incomplete'])

/** One open point about a rotation: which one it is, which parts belong to it, and what settles it right here. */
export function RotationPoint({
  point,
  rows,
  rotations,
  loading,
  disabled,
  onMount,
  onDetails,
  onReview,
}: {
  point: WorkshopLegacyConflict
  rows: ReadonlyMap<string, WorkshopRow>
  rotations: readonly RotationView[]
  loading?: boolean
  disabled?: boolean
  /** Records where a part was mounted. */
  onMount: (part: WorkshopRow) => void
  onDetails: () => void
  onReview: ReviewStart
}) {
  const { t } = useTranslation()
  const schema = useGearSchema()
  // The group as the form shows it; it can change elsewhere while the form is open.
  const [editing, setEditing] = useState<{ group?: RotationView; draft: Partial<RotationGroup> }>()
  const { rotation, target, record, code } = point
  const gear = rows.get(target.id)
  const current = rotations.find(item => item.id === rotation?.id)
  const positions = gear ? rotationPositions(gear, schema) : []
  const taken = new Set(rotations.filter(item => item.gearId === target.id).map(item => item.position))
  const free = positions.filter(position => !taken.has(position.key))
  const title = rotation?.name || t('workshop.rotation.title')
  const partName = (id: string) => {
    const part = rows.get(id)
    return part ? nameOf(part) : t('workshop.parts.unnamedPart')
  }
  const canSet = point.action === 'rotation' && !!gear && (!!current || !!free.length)

  function edit() {
    if (!gear) return
    const type = current ? current.partType : free[0].componentType
    const draft = rotationDraft(point, gear, current, id => {
      const part = rows.get(id)
      return (
        !!part &&
        !!type &&
        rotationEligiblePart(part, type, schema) &&
        !rotationPlace(part, target.id).lock &&
        !rotations.some(item => item.memberIds.includes(id))
      )
    })
    setEditing({ group: current, draft })
  }

  return (
    <>
      <div className="min-w-0 flex-1 basis-64 space-y-0.5 wrap-anywhere text-sm">
        <p>{[title, gear?.name].filter(Boolean).join(' · ')}</p>
        {rotation?.partId && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('workshop.review.rotation.concerns', { name: partName(rotation.partId) })}
          </p>
        )}
        {!!rotation?.memberIds.length && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('workshop.rotation.members')}
            {': '}
            {rotation.memberIds.map((id, index) => {
              const part = rows.get(id)
              return (
                <span key={id}>
                  {index > 0 && ', '}
                  {part && mountingCodes.has(code) ? (
                    <button
                      type="button"
                      className={linkClass.replace('text-sm', 'text-xs')}
                      disabled={disabled}
                      aria-label={t('workshop.review.rotation.addMounting', { name: nameOf(part) })}
                      onClick={() => onMount(part)}
                    >
                      {nameOf(part)}
                    </button>
                  ) : (
                    partName(id)
                  )}
                </span>
              )
            })}
          </p>
        )}
      </div>
      <div className="flex flex-wrap gap-2">
        {canSet && (
          <button type="button" className={secondaryClass} disabled={disabled || loading} onClick={edit}>
            {t(current ? 'workshop.rotation.editGroup' : 'workshop.rotation.create')}
          </button>
        )}
        <button type="button" className={secondaryClass} onClick={onDetails}>
          {t('workshop.review.openDetails')}
        </button>
        <button
          type="button"
          className={secondaryClass}
          disabled={disabled}
          onClick={() => onReview([rotationCommand(target.id, { kind: 'dismiss', point: { ...record, code } })])}
        >
          {t('workshop.review.rotation.dismiss')}
        </button>
      </div>
      {editing &&
        gear &&
        !disabled &&
        createPortal(
          <RotationEditor
            gear={gear}
            group={editing.group}
            draft={editing.draft}
            positions={positions}
            allGroups={rotations}
            inventory={[...rows.values()]}
            loading={loading}
            onClose={() => setEditing(undefined)}
            onSave={(value, speeds) =>
              onReview(
                [
                  ...speedChanges(schema, rows, speeds),
                  rotationCommand(
                    target.id,
                    editing.group
                      ? { kind: 'set', group: mergedRotation(editing.group, value, current ?? editing.group) }
                      : { kind: 'create', group: value },
                  ),
                ],
                () => setEditing(undefined),
              )
            }
          />,
          document.body,
        )}
    </>
  )
}
