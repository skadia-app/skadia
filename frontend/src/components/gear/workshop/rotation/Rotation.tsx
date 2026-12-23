import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, Ellipsis, Pencil, Plus, Repeat2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { rotationMetrics, type RotationMetric, formatUsageMetric, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { partPositionLabel } from '../partPresentation'
import { secondaryClass, primaryClass } from '../controls'
import { RotationEditor } from './RotationEditor'
import { RotationRow } from './RotationRow'
import { SwapDialog } from './SwapDialog'
import {
  driveSpeeds,
  enrolMember,
  holderText,
  limitStatus,
  missesSpeeds,
  partSpeeds,
  rotationCommand,
  rotationMountCommand,
  rotationPositions,
  speedChanges,
  speedMisfit,
} from './rotationModel'
import type { RotationProps } from './types'
import type { RotationMemberView, RotationView } from '@/api/workshop'
import { mergedRotation } from '../rebase'
import type { ResolvedChangeTime } from '../changeTimeValue'
import { nameOf } from '../rows'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'

export function Rotation(props: RotationProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const types = componentTypeMap(schema)
  const groups = props.rotations.filter(group => group.gearId === props.gear.target.id)
  const positions = rotationPositions(props.gear, schema)
  const canCreate = positions.some(position => groups.every(group => group.position !== position.key))
  const [creating, setCreating] = useState(false)
  const parts = new Map(props.inventory.filter(row => row.target.kind === 'part').map(part => [part.target.id, part]))
  if (!positions.length && !groups.length) return null

  return (
    <section className="min-w-0 space-y-4" aria-label={t('workshop.rotation.title')}>
      <div className="flex flex-wrap items-baseline justify-between gap-2 empty:hidden">
        {props.showTitle !== false && <h2 className="text-base font-semibold">{t('workshop.rotation.title')}</h2>}
        {canCreate && !props.readOnly && !!groups.length && (
          <button type="button" className={secondaryClass} onClick={() => setCreating(true)}>
            <Plus className="size-4" aria-hidden="true" />
            {t('workshop.rotation.create')}
          </button>
        )}
      </div>
      {groups.map(group => (
        <RotationSection
          key={group.id}
          group={group}
          {...props}
          types={types}
          parts={parts}
          positions={positions}
          positionLabel={
            localizeString(positions.find(position => position.key === group.position)?.labels, language) ||
            partPositionLabel(group.position, undefined, language, schema)
          }
        />
      ))}
      {!groups.length && (
        <div className="space-y-2 rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-800/50">
          <p>{t('workshop.rotation.noGroups')}</p>
          <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.rotation.setupHelp')}</p>
          {canCreate && !props.readOnly && (
            <button type="button" className={secondaryClass} onClick={() => setCreating(true)}>
              <Plus className="size-4" aria-hidden="true" />
              {t('workshop.rotation.createFirst')}
            </button>
          )}
        </div>
      )}
      {creating &&
        !props.readOnly &&
        createPortal(
          <RotationEditor
            gear={props.gear}
            positions={positions}
            allGroups={props.rotations}
            inventory={props.inventory}
            loading={props.loading}
            onClose={() => setCreating(false)}
            onSave={(settings, speeds) =>
              props.onReview(
                [
                  ...speedChanges(schema, parts, speeds),
                  rotationCommand(props.gear.target.id, { kind: 'create', group: settings }),
                ],
                () => setCreating(false),
              )
            }
          />,
          document.body,
        )}
    </section>
  )
}

function RotationSection({
  gear,
  group,
  positionLabel,
  positions,
  types,
  parts,
  inventory,
  loading,
  rotations,
  zone = 'UTC',
  focusId,
  readOnly,
  onReview,
  onNewPart,
  onMeasure,
  onPart,
}: RotationProps & {
  group: RotationView
  positionLabel: string
  positions: ReturnType<typeof rotationPositions>
  types: ReturnType<typeof componentTypeMap>
  parts: ReadonlyMap<string, RotationProps['gear']>
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const [settings, setSettings] = useState<{
    /** The group as the form shows it; it can change elsewhere while the form is open. */
    group: RotationView
    interval?: boolean
    member?: string
  }>()
  const [sort, setSort] = useState<RotationMetric>()
  const [pendingMember, setPendingMember] = useState<string>()
  const schema = useGearSchema()
  const section = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focusId !== group.id) return
    section.current?.focus({ preventScroll: true })
    section.current?.scrollIntoView?.({ block: 'nearest' })
  }, [focusId, group.id])
  const current = group.rows.find(row => row.partId === group.activePartId)
  const next = group.rows.find(row => row.partId === group.nextPartId && row.candidate.selectable)
  const pending = group.rows.find(row => row.partId === pendingMember && row.candidate.selectable)
  const reserves = group.rows.filter(row => row.partId !== group.activePartId)
  const stagedRows = sort
    ? [...reserves].sort((a, b) => {
        const left = a.lifetime[sort]?.value
        const right = b.lifetime[sort]?.value
        if (left === undefined || right === undefined) return left === right ? 0 : left === undefined ? 1 : -1
        return right - left
      })
    : reserves
  const groupName = group.name || positionLabel
  const replace = !!group.occupantPartId
  const metric = group.interval?.metric ?? 'distance_m'
  const limitLabel = group.interval && formatUsageMetric(metric, group.interval.limit, units)
  const partType = group.partType ?? positions.find(position => position.key === group.position)?.componentType
  const name = (id: string, number?: number) => {
    const part = parts.get(id)
    return nameOf({ name: part?.name ?? t('workshop.parts.unnamedPart'), number: part?.number ?? number })
  }
  const conciseName = (id: string) => parts.get(id)?.name ?? t('workshop.parts.unnamedPart')
  const message = rotationSummary(group, current, units, t)
  // Reserves that need a confirmation, e.g. past their limit, are never suggested but can still be swapped in.
  const manualChoice = reserves.some(row => row.candidate.selectable)
  const suggestionReason =
    group.noSuggestionReason === 'rotationPaused' || group.noSuggestionReason === 'noMembers'
      ? group.noSuggestionReason
      : manualChoice
        ? 'manualOnly'
        : 'noEligibleReserve'
  const slot = positions.find(position => position.key === group.position)
  const speedsOf = (row: RotationMemberView) => {
    const part = parts.get(row.partId)
    return part && partSpeeds(schema, part)
  }
  const drive = driveSpeeds(
    gear,
    slot,
    group.rows.map(row => ({ speeds: speedsOf(row), mounted: row.partId === group.activePartId })),
  )
  const asksSpeed = (row: RotationMemberView) =>
    !!row.candidate.confirmations?.includes('unknownSpeed') && missesSpeeds(schema, parts.get(row.partId), slot)

  function reviewSwap(row: RotationMemberView, time: Extract<ResolvedChangeTime, { ok: true }>, speeds?: number) {
    const move = rotationMountCommand(group, row, time)
    if (!move) return
    const recorded = speeds ? speedChanges(schema, parts, [{ partId: row.partId, speeds }], time.at) : []
    onReview([...recorded, move], closeSwap)
  }
  function closeSwap() {
    setPendingMember(undefined)
  }
  function choose(row: RotationMemberView) {
    if (!readOnly && row.candidate.selectable) setPendingMember(row.partId)
  }
  function enrollOccupant() {
    if (!group.occupantPartId || !group.canEnrollOccupant || readOnly) return
    // Its number of speeds is asked for in the group editor.
    if (missesSpeeds(schema, parts.get(group.occupantPartId), slot)) {
      setSettings({ group, member: group.occupantPartId })
      return
    }
    onReview([enrolMember(group, group.occupantPartId)])
  }

  return (
    <section
      ref={section}
      tabIndex={-1}
      className="min-w-0 space-y-3 rounded-sm focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
      aria-label={groupName}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h3 className="wrap-anywhere text-sm font-semibold">{groupName}</h3>
          {group.name && (
            <p className="wrap-anywhere text-xs text-neutral-500 dark:text-neutral-400">{positionLabel}</p>
          )}
        </div>
        <div className="flex flex-wrap gap-2">
          {readOnly ? (
            <span className="text-xs text-neutral-600 dark:text-neutral-400">
              {limitLabel ? t('workshop.rotation.every', { limit: limitLabel }) : t('workshop.rotation.noLimit')}
            </span>
          ) : (
            <>
              <button
                type="button"
                className={secondaryClass}
                title={t('workshop.rotation.editInterval')}
                onClick={() => setSettings({ group, interval: true })}
              >
                <Pencil className="size-3.5" aria-hidden="true" />
                {limitLabel ? t('workshop.rotation.every', { limit: limitLabel }) : t('workshop.rotation.setLimit')}
              </button>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type="button"
                    className={secondaryClass}
                    aria-label={t('workshop.rotation.actionsFor', { name: groupName })}
                  >
                    <Ellipsis className="size-4" aria-hidden="true" />
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem onSelect={() => setSettings({ group })}>
                    {t('workshop.rotation.editGroup')}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    onSelect={() =>
                      onReview([
                        rotationCommand(group.gearId, {
                          kind: 'dissolve',
                          group: { id: group.id, legacy: group.legacy },
                        }),
                      ])
                    }
                  >
                    {t('workshop.rotation.dissolve')}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </>
          )}
        </div>
      </div>
      <div className="flex flex-col gap-2 rounded-xl border border-neutral-200 bg-neutral-50 px-4 py-3 dark:border-neutral-800 dark:bg-neutral-900/60 sm:flex-row sm:items-center sm:justify-between">
        <div className="min-w-0 space-y-0.5">
          <p
            className={`flex items-baseline gap-1.5 text-base font-semibold ${!group.paused && current?.progress?.due ? 'text-rose-700 dark:text-rose-300' : ''}`}
          >
            {!group.paused && current?.progress?.due && (
              <AlertTriangle className="size-4 shrink-0 self-center" aria-hidden="true" />
            )}
            {message}
          </p>
          {current && next && (
            <p className="wrap-anywhere text-sm text-neutral-600 dark:text-neutral-400">
              {t('workshop.rotation.sequence', { from: conciseName(current.partId), to: conciseName(next.partId) })}
            </p>
          )}
          {!next && !group.paused && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t(`workshop.rotation.suggestion.${suggestionReason}`)}
            </p>
          )}
          {group.paused && replace && !group.activePartId && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t('workshop.rotation.unenrolledOccupant', { name: conciseName(group.occupantPartId ?? '') })}
            </p>
          )}
        </div>
        {next && !readOnly && (
          <button type="button" className={primaryClass} onClick={() => choose(next)}>
            <Repeat2 className="size-4 shrink-0" aria-hidden="true" />
            {t(replace ? 'workshop.rotation.replaceWith' : 'workshop.rotation.mountPart', {
              name: conciseName(next.partId),
            })}
          </button>
        )}
        {!next && !readOnly && group.canEnrollOccupant && (
          <button type="button" className={secondaryClass} onClick={enrollOccupant}>
            {t('workshop.rotation.enrollOccupant')}
          </button>
        )}
      </div>
      {reserves.length > 1 && (
        <label className="flex flex-wrap items-center gap-2 text-xs text-neutral-600 dark:text-neutral-400">
          {t('workshop.rotation.reserveSort')}
          <select
            className="min-w-0 rounded-lg border border-neutral-300 bg-white px-2 py-1 text-sm text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-950 dark:text-neutral-100"
            value={sort ?? ''}
            onChange={event => setSort(event.target.value ? (event.target.value as RotationMetric) : undefined)}
          >
            <option value="">{t('workshop.rotation.defaultSort')}</option>
            {rotationMetrics.map(option => (
              <option value={option} key={option}>
                {t(usageMetricLabels[option])}
              </option>
            ))}
          </select>
        </label>
      )}
      <ul className="divide-y divide-neutral-200 border-b border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
        {(current ? [current, ...stagedRows] : stagedRows).map(row => (
          <RotationRow
            key={row.partId}
            row={row}
            part={parts.get(row.partId)}
            name={name(row.partId, row.number)}
            label={conciseName(row.partId)}
            serial={parts.get(row.partId)?.number ?? row.number}
            types={types}
            active={row.partId === group.activePartId}
            replace={replace}
            holder={holderText({ today: row.availability }, inventory, t)}
            misfit={speedMisfit(speedsOf(row), drive, t)}
            metric={metric}
            lifetimeMetric={row.partId !== group.activePartId && sort ? sort : metric}
            hasInterval={!!group.interval}
            zone={zone}
            onPart={onPart ? () => onPart(row.partId) : undefined}
            onMeasure={
              !readOnly && onMeasure ? options => onMeasure({ kind: 'part', id: row.partId }, options) : undefined
            }
            onSwap={!readOnly ? () => choose(row) : undefined}
          />
        ))}
      </ul>
      {partType && onNewPart && !readOnly && (
        <button
          type="button"
          className={secondaryClass}
          onClick={() => onNewPart(partType, { gearId: group.gearId, position: group.position, rotationId: group.id })}
        >
          <Plus className="size-4" aria-hidden="true" />
          {t('workshop.rotation.createPart')}
        </button>
      )}
      {settings &&
        !readOnly &&
        createPortal(
          <RotationEditor
            gear={gear}
            group={settings.group}
            positions={positions}
            allGroups={rotations}
            inventory={inventory}
            loading={loading}
            intervalOnly={settings.interval}
            initialMember={settings.member}
            onClose={() => setSettings(undefined)}
            onSave={(value, speeds) =>
              onReview(
                [
                  ...speedChanges(schema, parts, speeds),
                  rotationCommand(group.gearId, { kind: 'set', group: mergedRotation(settings.group, value, group) }),
                ],
                () => setSettings(undefined),
              )
            }
          />,
          document.body,
        )}
      {!readOnly &&
        pending &&
        createPortal(
          <SwapDialog
            key={pending.partId}
            gear={gear}
            group={group}
            row={pending}
            zone={zone}
            from={group.occupantPartId && conciseName(group.occupantPartId)}
            name={conciseName(pending.partId)}
            asksSpeed={asksSpeed(pending)}
            drive={drive}
            onClose={closeSwap}
            onSwap={(time, speeds) => reviewSwap(pending, time, speeds)}
          />,
          document.body,
        )}
    </section>
  )
}

function rotationSummary(
  group: RotationView,
  current: RotationMemberView | undefined,
  units: ReturnType<typeof useUnitFormatters>,
  t: ReturnType<typeof useTranslation>['t'],
) {
  if (group.paused) return t('workshop.rotation.paused')
  if (!current) return t('workshop.rotation.emptySlot')
  if (!group.interval) return t('workshop.rotation.noLimit')
  const progress = current.progress
  const left = progress?.due ? -(progress.overrun ?? 0) : progress?.unclear ? undefined : progress?.remaining
  return limitStatus(group.interval.metric, left, units, t)
}
