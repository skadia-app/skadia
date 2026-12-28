import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  useCurrentInventory,
  useWorkshopRevision,
  type WorkshopRequest,
  type WorkshopChange,
  type WorkshopDirectSpan,
  type WorkshopMountUse,
  type WorkshopTarget,
  type WorkshopView,
  type WorkshopRow,
  type WorkshopResult,
  type WorkshopPreview,
} from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { CatalogImpact, savedCatalog } from './catalog/CatalogImpact'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ChangePreview } from './ChangePreview'
import { compareChangeInstants } from './changeTimeValue'
import { createWorkshopRequest, movedTo } from './changeRequest'
import { CostImpactView } from './costs/CostImpactView'
import { useRowNames } from './equipmentNames'
import { positionLabels } from './positionLabels'
import { previewLabel } from './previewNames'
import { IdentityImpact } from './IdentityImpact'
import { MaintenanceImpact } from './maintenance/MaintenanceImpact'
import { RotationImpact } from './rotation/RotationImpact'
import { ReviewImpact } from './review/ReviewImpact'
import type { ReviewLinks } from './review/reviewTypes'
import { isOlderRevision, oldestRevision, rebaseChanges, replacesRecords, type DraftBase } from './rebase'
import type { Refusal } from './refusal'
import { holderOf, lookup, mountedOn, targetKey, uniqueRows, withDetails } from './rows'
import { formatChangeInstant } from './dates'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { markReading } from './format'
import { bikeFamilyOf, layoutOf } from './editor/catalog'
import { bikeMountPositionLabel, bikePositionLabel } from './partPresentation'

type Batch = readonly WorkshopChange<object>[]
type Done = (result: WorkshopResult) => void
/** Takes the reason back to the editor when the change cannot be recorded as entered. */
export type Refused = (refusal: Refusal) => void
interface Review {
  /** The batch the dialog opened with. */
  request: WorkshopRequest
  /** The changes under review; after a change elsewhere they are applied to the state in `base`. */
  changes: Batch
  base: DraftBase
  /** The entries the user saw while changing them. */
  origin: readonly WorkshopRow[]
  /** The draft is known to be older than what the page has read since. */
  outdated: boolean
  done?: Done
  refused?: Refused
  /** Answers to the questions of the batch this one amends. */
  answers?: Readonly<Record<string, string>>
}
/**
 * Opens the confirmation. `done` closes the form the changes come from; without it there is none to go back to. `base` is the state the changes were built from: a draft that was open for a while passes
 * what it started with, never the page's newer revision. `refused` takes back why the change cannot be recorded.
 */
export type StartReview = (changes: Batch, done?: Done, base?: string | DraftBase, refused?: Refused) => void
/** The changes and their base with "now" at this moment. */
function atThisMoment(changes: Batch, base: DraftBase): { changes: Batch; base: DraftBase } {
  if (!base.now) return { changes, base }
  const now = new Date().toISOString()
  return { changes: movedTo(changes, base.now, now), base: { ...base, now } }
}
export function useConfirmation(
  view: WorkshopView,
  rows: readonly WorkshopRow[],
  links: ReviewLinks,
  /** The revision of the inventory among the rows, which can be older than the page. */
  inventoryRevision?: string,
) {
  const [pending, setPending] = useState<Review>()
  const currentRevision = useWorkshopRevision()
  const currentInventory = useCurrentInventory()
  const start: StartReview = (entered, done, from, refused) => {
    const built =
      typeof from === 'object'
        ? from
        : {
            revision:
              from ?? (replacesRecords(entered) ? oldestRevision(view.revision, inventoryRevision) : view.revision),
            rows,
            rotations: view.rotations,
          }
    const { changes, base } = atThisMoment(entered, built)
    const records = replacesRecords(entered)
    setPending({
      request: createWorkshopRequest(base.revision, changes),
      changes,
      base,
      origin: base.rows,
      outdated:
        typeof from !== 'string' &&
        (isOlderRevision(base.revision, view.revision) || (records && !!base.rowsOfOtherTime)),
      done,
      refused,
    })
  }
  // The rows of an earlier time say what a change replaces; places and names in the preview are those of today.
  const shown = pending
    ? pending.base.asOf
      ? uniqueRows(pending.base.rows, rows)
      : uniqueRows(rows, pending.base.rows)
    : rows
  const rowName = useRowNames(pending ? shown : [])
  function name(target: WorkshopTarget) {
    const row = lookup(shown, target)
    return row && rowName(row)
  }
  // Equipment of the same name is told apart in the effects as well, as in the choice before.
  const told = shown.map(row => (row.target.kind === 'gear' ? { ...row, name: rowName(row), number: undefined } : row))
  function amend(changes: Batch, revision: string, answers: Readonly<Record<string, string>>) {
    if (!pending) return
    const base = { ...pending.base, revision }
    const request = createWorkshopRequest(revision, changes)
    setPending({ ...pending, request, changes, base, outdated: false, answers })
  }
  /** The batch for the current state, with what was saved elsewhere since the draft was opened. */
  async function refresh({ request, ...review }: Review) {
    const records = replacesRecords(review.changes)
    const inventory = records
      ? await currentInventory(review.base.asOf)
      : { ...review.base, revision: await currentRevision() }
    // A change dated before what was saved in between would come before it and have no effect.
    const { changes, base } = atThisMoment(review.changes, review.base)
    const current: DraftBase = {
      ...inventory,
      rows: base.asOf ? withDetails(inventory.rows, base.rows) : inventory.rows,
      asOf: base.asOf,
      now: base.now,
    }
    const rebased = records ? rebaseChanges(changes, base, current) : changes
    // The dialog stays; only its batch and the state it is compared with move on. What differs only because the user
    // saw the entry at another time was not changed elsewhere.
    const next = {
      changes: rebased,
      base: records ? current : { ...base, revision: current.revision },
      origin: records && base.rowsOfOtherTime ? current.rows : review.origin,
    }
    setPending(shown => (shown?.request === request ? { ...shown, ...next } : shown))
    return createWorkshopRequest(inventory.revision, rebased)
  }
  const confirmation = pending && (
    <ChangePreview
      request={pending.request}
      zone={view.zone}
      targetLabel={name}
      rows={shown}
      answers={pending.answers}
      // Only a form has something to close once its change is saved.
      direct={!pending.done}
      onBack={refusal => {
        setPending(undefined)
        if (refusal) pending.refused?.(refusal)
      }}
      onCommitted={result => {
        setPending(undefined)
        pending.done?.(result)
      }}
      outdated={pending.outdated}
      // A catalog change replaces the whole personal catalog. Sending it again on top of a newer state would undo what
      // was saved in between, so its editor has to compare first.
      refreshRequest={savedCatalog(pending.changes) ? undefined : () => refresh(pending)}
    >
      {(preview, answers) => (
        <>
          <CatalogImpact changes={pending.changes} rows={shown} />
          <IdentityImpact
            operations={preview.operations}
            rows={uniqueRows(shown, pending.base.rows)}
            origin={pending.origin}
          />
          {!pending.base.asOf && <StaysMounted preview={preview} rows={shown} />}
          {!preview.merge && (
            <MountChanges preview={preview} zone={view.zone} name={previewLabel(preview, name)} rows={shown} />
          )}
          <MaintenanceImpact
            impact={preview.serviceImpact}
            operations={preview.operations}
            rows={told}
            names={preview.names}
            zone={view.zone}
          />
          <CostImpactView
            impact={preview.costImpact}
            operations={preview.operations}
            rows={told}
            zone={view.zone}
            receiptTitles={preview.receiptTitles}
            names={preview.names}
          />
          <RotationImpact
            inventory={shown}
            operations={preview.operations}
            references={preview.references}
            names={preview.names}
            rotations={pending.base.rotations ?? view.rotations}
            onEnroll={change => amend([...pending.changes, change], preview.revision, answers)}
          />
          <ReviewImpact
            {...links}
            inventory={shown}
            preview={preview}
            changes={pending.changes}
            zone={view.zone}
            onAmend={changes => amend(changes, preview.revision, answers)}
          />
        </>
      )}
    </ChangePreview>
  )
  return { start, confirmation }
}

/** Says how many parts stay on equipment that is retired. */
export function StaysMounted({ preview, rows }: { preview: WorkshopPreview; rows: readonly WorkshopRow[] }) {
  const { t } = useTranslation()
  const moved = new Set(preview.operations?.flatMap(op => op.data?.moves?.map(move => move.partId) ?? []))
  return preview.operations?.map(op => {
    if (op.kind !== 'status' || op.target.kind !== 'gear' || op.data?.state !== 'retired') return null
    const count = mountedOn(rows, op.target.id).filter(
      row => !moved.has(row.target.id) && !(row.at.parentId && moved.has(row.at.parentId)),
    ).length
    return count ? (
      <p key={op.id} className="text-sm">
        {t('workshop.equipment.status.stays', { count })}
      </p>
    ) : null
  })
}

export function MountChanges({
  preview,
  zone,
  name,
  rows,
}: {
  preview: WorkshopPreview
  zone: string
  name: (t: WorkshopTarget) => string | undefined
  rows: readonly WorkshopRow[]
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const position = positionLabels(rows, schema, language)
  const rowByTarget = new Map(rows.map(row => [targetKey(row.target), row]))
  const rowFor = (target: WorkshopTarget) => rowByTarget.get(targetKey(target))
  const directPosition = (mount: WorkshopDirectSpan) => {
    const part = rowFor({ kind: 'part', id: mount.partId })
    const unknownSide = !!part && bikeFamilyOf(schema, part) === 'shift_lever'
    if (!mount.bikePosition && !unknownSide) return mount.slot && position(mount.slot)
    const holder = holderOf(mount)
    const carrier = holder && rowFor(holder)
    return bikeMountPositionLabel(mount, carrier && layoutOf(schema, carrier), language, schema, unknownSide)
  }
  const created = new Map(
    preview.operations?.flatMap(o => (o.data?.identity ? [[o.target.id, o.data.identity.name] as const] : [])),
  )
  const label = (kind: string, id: string) =>
    created.get(id) ??
    name({ kind, id }) ??
    t(kind === 'gear' ? 'workshop.costs.fields.unknownGear' : 'workshop.costs.fields.unknownPart')
  const instant = (value: string) => formatChangeInstant(value, i18n.language, zone)
  const change = preview.mountImpact
  if (!change || ![change.before, change.after].some(v => v.direct?.length || v.effective?.length)) return null
  return (
    <section className="space-y-2 text-sm">
      <h3 className="font-medium">{t('workshop.shell.mounts')}</h3>
      <div className="grid gap-3 sm:grid-cols-2">
        {(['before', 'after'] as const).map(key => {
          const data = change[key]
          return (
            <div key={key} className="min-w-0 rounded-lg bg-neutral-50 p-3 dark:bg-neutral-900">
              <h4 className="font-medium">{t(`workshop.changes.preview.${key}`)}</h4>
              <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
                {data.direct?.map((d, i) => {
                  const mounting = data.effective?.find(e => takeoverAttachment(d, e))
                  const place = directPosition(d)
                  return (
                    <li className="py-2 wrap-anywhere" key={i}>
                      {label('part', d.partId)} →{' '}
                      {d.parentId ? label('part', d.parentId) : d.gearId ? label('gear', d.gearId) : '—'}
                      {place && (
                        <span className="text-xs text-neutral-600 dark:text-neutral-400">
                          {' · '}
                          {place}
                        </span>
                      )}
                      <p className="text-xs text-neutral-500">
                        {instant(mounting?.start ?? d.start)} – {d.end ? instant(d.end) : t('workshop.header.today')}
                      </p>
                      {mounting && (
                        <p className="text-xs text-neutral-500">
                          {t('workshop.changes.preview.positionFrom', { at: instant(d.start) })}
                        </p>
                      )}
                      <MountUsage use={data.effective?.find(e => sameMounting(d, e))} />
                    </li>
                  )
                })}
                {data.effective
                  ?.filter(e => !data.direct?.some(d => sameMounting(d, e)))
                  .map((s, i) => {
                    const bike = bikePositionLabel(s.position, language)
                    const place =
                      bike && s.positionFrom
                        ? t('workshop.bike.precisionPositionFrom', { position: bike, at: instant(s.positionFrom) })
                        : bike
                    return (
                      <li key={'e' + i} className="py-2 wrap-anywhere">
                        {label('part', s.partId)} → {label('gear', s.gearId)}
                        {place && <span className="text-xs text-neutral-600 dark:text-neutral-400"> · {place}</span>}
                        <p className="text-xs text-neutral-500">
                          {instant(s.start)} – {s.end ? instant(s.end) : t('workshop.header.today')}
                        </p>
                        <MountUsage use={s} />
                      </li>
                    )
                  })}
              </ul>
              {!data.direct?.length && !data.effective?.length && '—'}
            </div>
          )
        })}
      </div>
      {!preview.operations?.some(op => op.kind === 'merge') && (
        <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.shell.cancelLater')}</p>
      )}
    </section>
  )
}

function sameMounting(direct: WorkshopDirectSpan, use: WorkshopMountUse) {
  return (
    direct.gearId === use.gearId && direct.partId === use.partId && direct.start === use.start && direct.end === use.end
  )
}

// Only takeover can date an attachment back to an earlier mounting. A dated side describes
// its own section, with the usage of the entire mounting shown separately on the equipment.
function takeoverAttachment(direct: WorkshopDirectSpan, use: WorkshopMountUse) {
  return (
    !direct.positionReason &&
    direct.partId === use.partId &&
    !!use.positionFrom &&
    compareChangeInstants(use.positionFrom, direct.start) === 0
  )
}

/** What the activities prove for one mounting. */
function MountUsage({ use }: { use?: WorkshopMountUse }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  if (use?.activities === undefined) return null
  const { activities, distanceM, movingTimeS, totals } = use
  return (
    <p className="text-xs tabular-nums text-neutral-600 dark:text-neutral-400">
      {[
        markReading(totals?.activity_count, (count = activities) =>
          t('workshop.header.activityCount.other', { count }),
        ),
        !!distanceM &&
          markReading(totals?.distance_m, (value = distanceM) => formatUsageMetric('distance_m', value, units)),
        !!movingTimeS &&
          markReading(totals?.moving_time_s, (value = movingTimeS) => formatUsageMetric('moving_time_s', value, units)),
      ]
        .filter(Boolean)
        .join(' · ')}
    </p>
  )
}
