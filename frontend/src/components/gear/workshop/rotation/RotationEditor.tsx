import { useId, useState, type ReactNode } from 'react'
import { ArrowDown, ArrowUp } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { useGearSchema } from '@/lib/gearSchema'
import { metricInput, rotationMetrics, type RotationMetric, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { NumberField } from '../NumberField'
import { brandModelName } from '../identityCodes'
import { partPositionLabel, partStateLabel } from '../partPresentation'
import { secondaryClass, inputClass, CareForm } from '../controls'
import { SpeedField } from './SpeedField'
import type { RotationProps } from './types'
import type { RotationGroup, RotationView, WorkshopRow } from '@/api/workshop'
import {
  driveSpeeds,
  groupSettings,
  holderText,
  missesSpeeds,
  partSpeeds,
  rotationEligiblePart,
  rotationPlace,
  speedMisfit,
  typedSpeeds,
  type RotationLock,
  type RotationPlace,
} from './rotationModel'
import { nameOf } from '../rows'
import { WorkshopDialog } from '../WorkshopDialog'

interface Candidate {
  id: string
  part?: WorkshopRow
  place: RotationPlace
  lock?: RotationLock
}

interface RotationEditorProps {
  gear: RotationProps['gear']
  group?: RotationView
  positions: readonly WorkshopSlot[]
  allGroups: readonly RotationView[]
  inventory: RotationProps['inventory']
  loading?: boolean
  intervalOnly?: boolean
  /** A part to start with, e.g. the mounted one that is not part of the group yet. */
  initialMember?: string
  /** What the form starts with instead of the current settings. */
  draft?: Partial<RotationGroup>
  onClose: () => void
  /** The group, and the numbers of speeds to record on its parts. */
  onSave: (value: Omit<RotationGroup, 'createdAt'>, speeds: readonly { partId: string; speeds: number }[]) => void
}

export function RotationEditor({
  gear,
  group,
  positions,
  allGroups,
  inventory,
  loading,
  intervalOnly,
  initialMember,
  draft,
  onClose,
  onSave,
}: RotationEditorProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const positionName = (key: string) => partPositionLabel(key, undefined, language, schema)
  const units = useUnitFormatters().options.units
  const gearId = gear.target.id
  const initial: Partial<RotationGroup> = { ...group, ...draft }
  const joining = initialMember && !group?.memberIds.includes(initialMember) ? [initialMember] : []
  const usedPositions = new Set(
    allGroups.filter(item => item.gearId === gearId && item.id !== group?.id).map(item => item.position),
  )
  const options = positions.filter(position => !usedPositions.has(position.key))
  const [position, setPosition] = useState(group?.position ?? options[0]?.key ?? '')
  const [name, setName] = useState(initial.name ?? '')
  const [memberIds, setMemberIds] = useState([...(initial.memberIds ?? []), ...joining])
  const [explicit, setExplicit] = useState(!!initial.order?.length)
  const [order, setOrder] = useState([...(initial.order ?? initial.memberIds ?? []), ...joining])
  const [typed, setTyped] = useState<Readonly<Record<string, string>>>({})
  const [metric, setMetric] = useState<RotationMetric>(initial.interval?.metric ?? 'distance_m')
  const [hasLimit, setHasLimit] = useState(!!initial.interval || !!intervalOnly)
  const originalLimit = (candidate: RotationMetric) =>
    initial.interval?.metric === candidate ? initial.interval.limit : undefined
  const limitText = (candidate: RotationMetric) => {
    const original = originalLimit(candidate)
    return original === undefined ? '' : metricInput(candidate, units).text(original)
  }
  const [limit, setLimit] = useState(() => limitText(metric))
  const input = metricInput(metric, units)
  const canonicalLimit = input.value(limit, originalLimit(metric))
  const validLimit = !hasLimit || (!!limit && Number.isFinite(canonicalLimit) && canonicalLimit > 0)

  const currentSlot =
    options.find(slot => slot.key === position) ??
    (group?.partType ? { key: group.position, componentType: group.partType } : undefined)
  const labels = new Map(inventory.map(part => [part.target.id, nameOf(part)]))
  const otherGroups = new Map(
    allGroups
      .filter(item => item.id !== group?.id)
      .flatMap(item => item.memberIds.map(id => [id, item.name || positionName(item.position)] as const)),
  )
  const rows = new Map(inventory.filter(row => row.target.kind === 'part').map(part => [part.target.id, part]))
  const label = (id: string) => labels.get(id) ?? t('workshop.parts.unnamedPart')
  const asksSpeeds = (id: string) => missesSpeeds(schema, rows.get(id), currentSlot)
  function speedsOf(id: string) {
    const part = rows.get(id)
    return part && (partSpeeds(schema, part) ?? (asksSpeeds(id) ? typedSpeeds(typed[id]) : undefined))
  }
  const drive = driveSpeeds(
    gear,
    currentSlot,
    memberIds.map(id => ({ speeds: speedsOf(id), mounted: rows.get(id)?.today.gearId === gearId })),
  )
  // Members the group already had may stay as they are; only a new one must fit.
  const isNew = (id: string) => !group?.memberIds.includes(id)
  const misfit = (id: string) => speedMisfit(speedsOf(id), drive, t)
  const missesOwnSpeeds = (id: string) => asksSpeeds(id) && typedSpeeds(typed[id]) === undefined
  const unfit = intervalOnly
    ? undefined
    : memberIds.find(id => (isNew(id) || !!typed[id]) && (missesOwnSpeeds(id) || !!misfit(id)))
  /** What keeps the group from being saved. */
  function problem() {
    if (!position) return t('workshop.rotation.missingPosition')
    if (!validLimit) return t('workshop.rotation.positiveLimit')
    if (!unfit) return undefined
    return missesOwnSpeeds(unfit)
      ? t('workshop.rotation.missingSpeeds', { name: label(unfit) })
      : `${label(unfit)}: ${misfit(unfit)}`
  }
  const candidates: Candidate[] = [
    ...inventory
      .filter(
        part =>
          part.target.kind === 'part' &&
          (memberIds.includes(part.target.id) ||
            group?.memberIds.includes(part.target.id) ||
            (currentSlot &&
              part.today.state !== 'retired' &&
              part.today.state !== 'consumed' &&
              rotationEligiblePart(part, currentSlot.componentType, schema))),
      )
      .map(part => ({ id: part.target.id, part, ...rotationPlace(part, gearId) })),
    ...(loading ? [] : memberIds.filter(id => !rows.has(id)).map(id => ({ id, place: 'other' as const }))),
  ]

  /** Where a part is, in words: the equipment or assembly that holds it, or what is unclear about it. */
  function whereabouts({ part, place, lock }: Candidate) {
    if (!part) return undefined
    if (lock === 'unconfirmed') return t('workshop.rotation.join.unconfirmed')
    if (lock === 'unknown') return t('workshop.rotation.join.placeUnknown')
    if (lock === 'attachedToAssembly' || lock === 'mountedElsewhere') return holderText(part, inventory, t)
    if (lock === 'ended' || (place === 'here' && part.today.presumedGearId)) return t(partStateLabel(part.today))
    return undefined
  }

  function selectPosition(next: string) {
    setPosition(next)
    const slot = options.find(option => option.key === next)
    if (!slot) return
    const kept = memberIds.filter(id => {
      const part = rows.get(id)
      return part && rotationEligiblePart(part, slot.componentType, schema)
    })
    setMemberIds(kept)
    setOrder(previous => previous.filter(id => kept.includes(id)))
  }

  function toggleMember(id: string) {
    if (memberIds.includes(id)) {
      setMemberIds(memberIds.filter(memberId => memberId !== id))
      setOrder(previous => previous.filter(memberId => memberId !== id))
    } else {
      setMemberIds([...memberIds, id])
      setOrder(previous => [...previous, id])
    }
  }

  function moveMember(index: number, direction: -1 | 1) {
    const next = index + direction
    if (next < 0 || next >= order.length) return
    const moved = [...order]
    const item = moved[index]
    moved[index] = moved[next]
    moved[next] = item
    setOrder(moved)
  }

  return (
    <WorkshopDialog
      title={t(
        intervalOnly
          ? 'workshop.rotation.editInterval'
          : group
            ? 'workshop.rotation.editGroup'
            : 'workshop.rotation.create',
      )}
      maxWidth="max-w-xl"
      onClose={onClose}
    >
      <CareForm
        problem={problem()}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          if (problem()) return
          const interval = hasLimit ? { metric, limit: canonicalLimit } : undefined
          if (group && intervalOnly) onSave({ ...groupSettings(group), interval }, [])
          else
            onSave(
              {
                id: group?.id ?? '',
                gearId,
                position,
                legacy: group?.legacy,
                name: name.trim() || undefined,
                memberIds,
                order: explicit && memberIds.length ? order : undefined,
                interval,
              },
              memberIds.flatMap(id => {
                const speeds = asksSpeeds(id) && typedSpeeds(typed[id])
                return speeds ? [{ partId: id, speeds }] : []
              }),
            )
        }}
      >
        {!intervalOnly && (
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="grid gap-1 text-sm font-medium">
              {t('workshop.rotation.name')}
              <input className={inputClass} value={name} onChange={event => setName(event.target.value)} />
            </label>
            <label className="grid gap-1 text-sm font-medium">
              {t('workshop.rotation.position')}
              <select
                className={inputClass}
                value={position}
                disabled={!!group}
                onChange={event => selectPosition(event.target.value)}
                required
              >
                {group && !options.some(slot => slot.key === group.position) && (
                  <option value={group.position}>{positionName(group.position)}</option>
                )}
                {options.map(slot => (
                  <option value={slot.key} key={slot.key}>
                    {localizeString(slot.labels, language) || positionName(slot.key)}
                  </option>
                ))}
              </select>
            </label>
          </div>
        )}
        <fieldset className="space-y-2">
          <legend className="mb-1 text-sm font-semibold">{t('workshop.rotation.interval')}</legend>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={hasLimit}
              onChange={event => setHasLimit(event.target.checked)}
              className="accent-accent-DEFAULT"
            />
            {t('workshop.rotation.useLimit')}
          </label>
          {hasLimit && (
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="grid gap-1 text-sm font-medium">
                {t('workshop.rotation.metric')}
                <select
                  className={inputClass}
                  value={metric}
                  onChange={event => {
                    const nextMetric = event.target.value as RotationMetric
                    setMetric(nextMetric)
                    setLimit(limitText(nextMetric))
                  }}
                >
                  {rotationMetrics.map(option => (
                    <option key={option} value={option}>
                      {t(usageMetricLabels[option])}
                    </option>
                  ))}
                </select>
              </label>
              <label className="grid gap-1 text-sm font-medium">
                {t('workshop.rotation.limitInput', { unit: input.unit })}
                <NumberField
                  className={inputClass}
                  required
                  value={limit}
                  onChange={setLimit}
                  aria-invalid={limit !== '' && !validLimit}
                />
              </label>
            </div>
          )}
        </fieldset>
        {!intervalOnly && (
          <>
            <fieldset className="space-y-2">
              <legend className="mb-1 text-sm font-semibold">{t('workshop.rotation.members')}</legend>
              {!candidates.length && (
                <p role={loading ? 'status' : undefined} className="text-sm text-neutral-600 dark:text-neutral-400">
                  {t(loading ? 'workshop.parts.loading' : 'workshop.rotation.noMembersAvailable')}
                </p>
              )}
              {(['here', 'stock', 'other'] as const).map(place => {
                const list = candidates.filter(candidate => candidate.place === place)
                return list.length ? (
                  <section key={place} aria-label={t(`workshop.rotation.join.${place}`)}>
                    <h3 className="text-xs text-neutral-600 dark:text-neutral-400">
                      {t(`workshop.rotation.join.${place}`)}
                    </h3>
                    <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
                      {list.map(candidate => {
                        const { id, part, lock } = candidate
                        const checked = memberIds.includes(id)
                        const speeds = part && partSpeeds(schema, part)
                        const wrong = misfit(id)
                        const facts = [
                          part && brandModelName(part),
                          speeds !== undefined && !wrong && t('workshop.rotation.join.speeds', { count: speeds }),
                          otherGroups.has(id) && t('workshop.rotation.memberOf', { group: otherGroups.get(id) }),
                          whereabouts(candidate),
                          wrong,
                          asksSpeeds(id) && t('workshop.rotation.reservation.unknownSpeed'),
                        ].filter(Boolean)
                        return (
                          <MemberChoice
                            key={id}
                            name={label(id)}
                            facts={facts.join(' · ')}
                            checked={checked}
                            locked={!checked && isNew(id) && (!!lock || !!wrong)}
                            onToggle={() => toggleMember(id)}
                          >
                            {checked && asksSpeeds(id) && (
                              <SpeedField
                                name={label(id)}
                                value={typed[id] ?? ''}
                                drive={drive}
                                required={isNew(id)}
                                onChange={value => setTyped(previous => ({ ...previous, [id]: value }))}
                              />
                            )}
                          </MemberChoice>
                        )
                      })}
                    </ul>
                  </section>
                ) : null
              })}
            </fieldset>
            <fieldset className="space-y-2">
              <legend className="mb-1 text-sm font-semibold">{t('workshop.rotation.order')}</legend>
              <label className="flex items-center gap-2 text-sm">
                <input
                  type="checkbox"
                  checked={explicit}
                  onChange={event => setExplicit(event.target.checked)}
                  className="accent-accent-DEFAULT"
                />
                {t('workshop.rotation.explicitOrder')}
              </label>
              {!explicit && (
                <p className="text-sm text-neutral-500 dark:text-neutral-400">
                  {t('workshop.rotation.automaticOrder')}
                </p>
              )}
              {explicit && (
                <ol className="space-y-1">
                  {order.map((id, index) => (
                    <li key={id} className="flex min-w-0 items-center justify-between gap-2 text-sm">
                      <span className="wrap-anywhere">
                        {index + 1}. {label(id)}
                      </span>
                      <span className="flex shrink-0 gap-1">
                        <button
                          type="button"
                          data-edits
                          className={secondaryClass}
                          disabled={index === 0}
                          title={t('workshop.rotation.moveUp', { name: label(id) })}
                          aria-label={t('workshop.rotation.moveUp', { name: label(id) })}
                          onClick={() => moveMember(index, -1)}
                        >
                          <ArrowUp className="size-4" aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          data-edits
                          className={secondaryClass}
                          disabled={index === order.length - 1}
                          title={t('workshop.rotation.moveDown', { name: label(id) })}
                          aria-label={t('workshop.rotation.moveDown', { name: label(id) })}
                          onClick={() => moveMember(index, 1)}
                        >
                          <ArrowDown className="size-4" aria-hidden="true" />
                        </button>
                      </span>
                    </li>
                  ))}
                </ol>
              )}
            </fieldset>
          </>
        )}
      </CareForm>
    </WorkshopDialog>
  )
}

/** One part to choose, with what speaks for or against it beside its name. */
function MemberChoice({
  name,
  facts,
  checked,
  locked,
  onToggle,
  children,
}: {
  name: string
  facts: string
  checked: boolean
  locked: boolean
  onToggle: () => void
  children?: ReactNode
}) {
  const id = useId()
  return (
    <li className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2 py-2 text-sm">
      <label className={`flex min-w-0 flex-1 basis-56 items-start gap-2 ${locked ? '' : 'cursor-pointer'}`}>
        <input
          type="checkbox"
          checked={checked}
          disabled={locked}
          onChange={onToggle}
          aria-labelledby={`${id}-name`}
          aria-describedby={facts ? `${id}-facts` : undefined}
          className="mt-0.5 size-4 shrink-0 accent-accent-DEFAULT"
        />
        <span className="min-w-0 wrap-anywhere">
          <span id={`${id}-name`} className={locked ? 'text-neutral-600 dark:text-neutral-400' : ''}>
            {name}
          </span>
          {facts && (
            <span id={`${id}-facts`} className="block text-xs text-neutral-600 dark:text-neutral-400">
              {facts}
            </span>
          )}
        </span>
      </label>
      {children}
    </li>
  )
}
