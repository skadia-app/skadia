import { useEffect, useId, useMemo, useRef, useState } from 'react'
import type { Attribute, ComponentType } from '@/lib/generatedGearSchema'
import ConfirmModal from '@/components/ConfirmModal'
import { Copy, Plus, ChevronLeft } from 'lucide-react'
import type { WorkshopChange, WorkshopRow } from '@/api/workshop'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchemaQuery, type EffectiveGearSchema, type PersonalCatalog } from '@/lib/gearSchema'
import { isRemovedType, optionSetOptions, typesByKey } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { Section } from '../editor/fields'
import { reportInvalidField } from '../../formValidity'
import { inputClass, linkButtonClass, mutedClass, PrimaryAction, primaryClass, secondaryClass } from '../controls'
import { fieldFormat } from '../editor/options'
import { fieldValueText } from '../partFields'
import { danger, useLabels } from './controls'
import { AttributeEditor, EquipmentType, PartType } from './Types'
import { TemplateEditor } from './TemplateEditor'
import { promote, type Definitions } from './capture'
import { Capture } from './Capture'
import {
  mergeDraft,
  catalogChange,
  copyTemplate,
  createEntry,
  dropOverride,
  kinds,
  overridesOf,
  position,
  removeEntry,
  title,
  usesOptions,
  type Kind,
  type Named,
  type Icon,
  type Selection,
  type Template,
} from './model'
import { type PartUsage, partGroup, partGroupLabel, partUsage, partUsages, severalSports } from '../partGroups'
import { partSearchTypes } from '../partTree'
import { partTypeGroups } from './typeGroups'
import { TypeFacts } from './TypeFacts'
import { positionFacts } from './facts'
import { type EditSession, setCapture, setEdit, startCapture, useCatalogDrafts } from './drafts'
import { dropLostDefaults } from './prune'
import { usageIndex, usageText } from './usage'
import { validate, type Problem } from './validate'
import { LoadFailed, Loading } from '../readState'

export interface CatalogManagerProps {
  definitions?: Definitions
  PartIcon?: Icon
  revision: string
  /** Shows the change for confirmation; `saved` tells the editor that it was confirmed. */
  onReview: (changes: WorkshopChange[], revision: string, saved: () => void) => void
  onApply?: (template: Template) => void
  pending?: boolean
  equipment?: readonly WorkshopRow[]
  inventory?: readonly WorkshopRow[]
}

function Problems({
  schema,
  snapshot,
  problems,
}: {
  schema: EffectiveGearSchema
  /** Names what the draft no longer has. */
  snapshot: EffectiveGearSchema
  problems: Problem[]
}) {
  const { t, language } = useLabels()
  function find(schema: EffectiveGearSchema, key: string) {
    for (const kind of kinds) {
      const item = schema[kind]?.find(v => v.key === key)
      if (item) return title(item, language)
    }
    for (const template of schema.templates ?? []) {
      const item = template.slots?.find(s => s.key === key)
      if (item) return [title(template, language), position(item, schema, language)].filter(Boolean).join(' · ')
    }
    const field = schema.attributes.find(a => usesOptions(a, key))
    return field ? title(field, language) : ''
  }
  const name = (key?: string) => (key ? find(schema, key) || find(snapshot, key) : '')
  return (
    <ul
      role="alert"
      className="space-y-2 rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-sm text-rose-800 dark:border-rose-800 dark:bg-rose-950/30 dark:text-rose-200"
    >
      {problems.map(p => (
        <li key={[p.code, p.key, p.ref].join()}>
          {[
            name(p.key),
            p.ref && (name(p.ref) || t('workshop.catalog.unknownField')),
            t('workshop.catalog.errors.' + p.code),
          ]
            .filter(Boolean)
            .join(' · ')}
        </li>
      ))}
    </ul>
  )
}

function Edit({
  session,
  setSession,
  pending,
  onSubmit,
  blocked,
  remove,
  usage,
  PartIcon,
}: {
  PartIcon?: Icon
  session: EditSession
  /** The entry or customization the draft removes. */
  remove?: Named
  /** Where the entry is used so far; absent for a new one. */
  usage?: string
  setSession: (session?: EditSession) => void
  pending?: boolean
  onSubmit: (draft: PersonalCatalog) => void
  /** Why the draft cannot be saved: the catalog changed elsewhere or its current state could not be loaded. */
  blocked?: 'stale' | 'failed'
}) {
  const { t, language, label } = useLabels()
  const { snapshot, draft, selected, imported } = session
  const { kind, key } = selected
  const [attempted, setAttempted] = useState(false)
  const [discarding, setDiscarding] = useState(false)
  const alert = useRef<HTMLDivElement>(null)
  const form = useRef<HTMLFormElement>(null)
  const schema = useMemo(() => mergeDraft(snapshot, draft), [snapshot, draft])
  const item = remove ?? schema[kind]?.find(v => v.key === key)
  const change = (next: PersonalCatalog) => {
    const { draft: kept, dropped } = dropLostDefaults(snapshot, draft, next)
    setSession({ ...session, draft: kept, touched: true, dropped: dropped.length ? dropped : session.dropped })
  }
  const lost = session.dropped?.flatMap(
    key => snapshot.attributes.concat(schema.attributes).find(a => a.key === key) ?? [],
  )
  const fields = { PartIcon, schema, draft, change, typeKey: key }
  const template = draft.templates?.find(v => v.key === key)
  const errors = attempted || remove ? validate(snapshot, draft) : []
  const name = item ? title(item, language) : ''
  const submit = () => {
    if (blocked || pending || reportInvalidField(form.current)) return
    if (validate(snapshot, draft).length) {
      setAttempted(true)
      requestAnimationFrame(() => alert.current?.focus())
      return
    }
    onSubmit(draft)
  }
  if (remove && !blocked && !errors.length)
    return (
      <ConfirmModal
        title={t('workshop.catalog.remove', { name })}
        message={t('workshop.catalog.removalHelp')}
        confirmLabel={t('workshop.editor.review')}
        isPending={pending}
        onClose={() => setSession(undefined)}
        onConfirm={submit}
      />
    )
  return (
    <form
      ref={form}
      noValidate
      onSubmit={event => {
        event.preventDefault()
        submit()
      }}
      className="min-w-0 space-y-4"
    >
      <h3 className="text-lg font-semibold">{name || t('workshop.catalog.new.' + kind)}</h3>
      {!remove && (
        <div className={'max-w-prose space-y-1 ' + mutedClass}>
          {usage && (
            <p>
              {t('workshop.catalog.usage.label')}: {usage}
            </p>
          )}
          <p>{t('workshop.catalog.effect.' + kind)}</p>
        </div>
      )}
      {blocked && (
        <p role="alert" className="text-amber-800 dark:text-amber-200">
          {t(blocked === 'stale' ? 'workshop.catalog.stale' : 'common.viewLoadError')}
        </p>
      )}
      {remove ? (
        <p>{t('workshop.catalog.removalHelp')}</p>
      ) : (
        <fieldset disabled={pending || !!blocked} className="min-w-0 space-y-3">
          {imported && imported.length > 1 && (
            <div className="flex flex-wrap gap-2">
              {draft.templates
                ?.filter(t => imported.includes(t.key))
                .map(v => (
                  <button
                    type="button"
                    className={v.key === key ? primaryClass : secondaryClass}
                    aria-pressed={v.key === key}
                    key={v.key}
                    onClick={() =>
                      // Text that is no number would be gone with the form it was typed in.
                      !reportInvalidField(form.current) &&
                      setSession({ ...session, selected: { kind: 'templates', key: v.key } })
                    }
                  >
                    {title(v, language) || t('common.untitled')}
                  </button>
                ))}
            </div>
          )}
          {kind === 'templates' && template && <TemplateEditor key={key} {...fields} template={template} />}
          {kind === 'componentTypes' && <PartType {...fields} />}
          {kind === 'gearTypes' && <EquipmentType {...fields} />}
          {kind === 'attributes' && <AttributeEditor promoted={session.promoted} {...fields} />}
        </fieldset>
      )}
      {!!lost?.length && (
        <p role="status" className={mutedClass}>
          {t('workshop.catalog.defaultsDropped', { count: lost.length, fields: lost.map(label).join(', ') })}
        </p>
      )}
      {!!errors.length && (
        <div ref={alert} tabIndex={-1}>
          <Problems schema={schema} snapshot={snapshot} problems={errors} />
        </div>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200 pt-4 dark:border-neutral-700">
        <button
          className={linkButtonClass}
          type="button"
          onClick={() => (session.touched ? setDiscarding(true) : setSession(undefined))}
          disabled={pending}
        >
          <ChevronLeft className="size-4" aria-hidden />
          {t('common.cancel')}
        </button>
        {session.touched && <p className={'grow text-right ' + mutedClass}>{t('workshop.catalog.draftKept')}</p>}
        <PrimaryAction
          problem={blocked || errors.length ? t('workshop.editor.errors.above') : undefined}
          busy={pending && t('common.loading')}
        />
      </div>
      {discarding && (
        <ConfirmModal
          title={t('workshop.catalog.discard')}
          message={t('workshop.catalog.discardHelp')}
          confirmLabel={t('workshop.catalog.discardConfirm')}
          cancelLabel={t('workshop.catalog.discardCancel')}
          onConfirm={() => setSession(undefined)}
          onClose={() => setDiscarding(false)}
        />
      )}
    </form>
  )
}

/** What a template places where, with the conditions and tasks of each position. */
function Positions({
  template,
  schema,
  icons,
  PartIcon,
}: {
  template: Template
  schema: EffectiveGearSchema
  icons: ReadonlyMap<string, ComponentType>
  PartIcon?: Icon
}) {
  const { t, language } = useLabels()
  const units = useUnitFormatters()
  return (
    <ul className="grid gap-x-4 gap-y-1 sm:grid-cols-2">
      {template.slots?.map(s => {
        const facts = positionFacts(template, s, { schema, language, t, units })
        return (
          <li key={s.key} className="min-w-0">
            <span className="flex items-center gap-1.5">
              {PartIcon && <PartIcon typeKey={s.componentType} types={icons} />}
              {facts.name}
            </span>
            {[
              [facts.type, facts.alternatives, facts.multiple, ...facts.conditions].filter(Boolean).join(' · '),
              ...facts.tasks.map(task => `${task.name}: ${task.rule}`),
            ]
              .filter(Boolean)
              .map(text => (
                <span key={text} className={'block ' + mutedClass}>
                  {text}
                </span>
              ))}
          </li>
        )
      })}
    </ul>
  )
}

export function CatalogManager(props: CatalogManagerProps) {
  const session = useAuthSessionRevision()
  return <Catalog key={session} {...props} />
}
function Catalog({
  PartIcon,
  definitions,
  revision,
  onReview,
  onApply,
  pending,
  equipment = [],
  inventory = [],
}: CatalogManagerProps) {
  const { t, language } = useLabels()
  const listId = useId()
  const { data, refetch, isFetching, isError } = useGearSchemaQuery()
  const [verified, setVerified] = useState('')
  const { edit, capture } = useCatalogDrafts()
  const [removal, setRemoval] = useState<{ session: EditSession; entry: Named }>()
  const session = removal?.session ?? edit
  const [kind, setKind] = useState<Kind>('templates')
  const [search, setSearch] = useState('')
  const [usage, setUsage] = useState<PartUsage | ''>('')
  const [saved, setSaved] = useState<{ key: string; name: string; removed: boolean }>()
  useEffect(() => {
    let active = true
    void refetch().then(result => {
      if (!active || !result.isSuccess || !result.data) return
      setVerified(revision)
    })
    return () => {
      active = false
    }
  }, [refetch, revision])
  const schema = data?.schema
  const latest = useRef<HTMLLIElement>(null)
  const ready = !!data && !!revision && verified === revision && !isFetching && !isError
  // The draft builds on one state of the catalog. Other changes of the workshop, also own ones, leave that state alone.
  const unchanged = !!session && (session.etag ? data?.etag === session.etag : schema === session.snapshot)
  function submit(draft: PersonalCatalog) {
    if (!session) return
    const { kind, key } = session.selected
    const removed = !!removal
    const item = removal?.entry ?? mergeDraft(session.snapshot, draft)[kind]?.find(v => v.key === key)
    onReview([catalogChange(draft)], revision, () => {
      setEdit(undefined)
      setCapture(undefined)
      setRemoval(undefined)
      // An earlier search or filter would hide what was just saved.
      setSearch('')
      setUsage('')
      setKind(kind)
      setSaved({ key, name: item ? title(item, language) : '', removed })
    })
    setRemoval(undefined)
  }
  useEffect(() => {
    if (!ready || !saved || saved.removed) return
    latest.current?.scrollIntoView?.({ block: 'center' })
    latest.current?.focus({ preventScroll: true })
  }, [ready, saved])
  const own = schema?.personal ?? {}
  const icons = typesByKey(schema?.componentTypes)
  const rows = [...equipment, ...inventory]
  const usageOf = schema && usageIndex(schema, kind, rows, language)
  const example = (field: Attribute) => {
    const value = rows.find(row => row.attributes?.[field.key] != null)?.attributes?.[field.key]
    return schema && fieldValueText(value, field, set => optionSetOptions(schema, set), t, language)
  }
  const isOwn = (row: Named) => own[kind]?.some(v => v.key === row.key)
  const hasOverride = (item: Named) => overridesOf(own, kind)[item.key]
  const term = search.trim().toLocaleLowerCase(language)
  const available = (schema?.[kind] ?? []).filter(row => !('hidden' in row && row.hidden) || hasOverride(row))
  const names = {
    t,
    language,
    sports: severalSports(kind === 'componentTypes' ? available.map(row => partGroup(icons, row.key)) : []),
    fallback: t('workshop.catalog.otherTypes'),
  }
  const synonyms = partSearchTypes(icons, search)
  const matches = (row: Named) =>
    title(row, language).toLocaleLowerCase(language).includes(term) ||
    (kind === 'componentTypes' &&
      (synonyms.has(row.key) ||
        // A type that is no longer offered, such as a front tire, leads to the type it specializes.
        !!schema?.componentTypes?.some(
          type => type.hidden && !isRemovedType(type) && type.parentKey === row.key && synonyms.has(type.key),
        ) ||
        partGroupLabel(partGroup(icons, row.key), names).toLocaleLowerCase(language).includes(term)))
  const list = available.filter(
    row => matches(row) && (kind !== 'componentTypes' || !usage || partUsage(icons, row.key) === usage),
  )
  function begin(selected: Selection, draft: PersonalCatalog, other: Partial<EditSession> = {}) {
    if (!ready || !data) return
    setSaved(undefined)
    setEdit({ revision, etag: data.etag, snapshot: data.schema, draft, selected, ...other })
  }
  function add(entries: Named[], touched = false) {
    const selected = { kind, key: entries[0].key }
    begin(
      selected,
      { ...own, [kind]: [...(own[kind] ?? []), ...entries] },
      { imported: entries.map(e => e.key), touched },
    )
  }
  function remove(row: Named) {
    const draft = isOwn(row) ? removeEntry(own, kind, row.key) : dropOverride(own, kind, row.key)
    if (!ready || !data) return
    const selected = { kind, key: row.key }
    setRemoval({ session: { revision, etag: data.etag, snapshot: data.schema, draft, selected }, entry: row })
  }
  return (
    <section className="min-w-0 space-y-4 text-sm wrap-anywhere">
      <h2 className="text-xl font-semibold">{t('workshop.catalog.title')}</h2>
      {session ? (
        <Edit
          PartIcon={PartIcon}
          session={session}
          remove={removal?.entry}
          usage={
            session.snapshot[session.selected.kind]?.some(item => item.key === session.selected.key)
              ? usageText(usageIndex(session.snapshot, session.selected.kind, rows, language)(session.selected.key), t)
              : undefined
          }
          setSession={removal ? () => setRemoval(undefined) : setEdit}
          pending={pending || (!ready && !isError)}
          onSubmit={submit}
          blocked={isError ? 'failed' : ready && !unchanged ? 'stale' : undefined}
        />
      ) : (
        <>
          <div className="flex flex-wrap gap-1 border-b border-neutral-200 dark:border-neutral-700">
            {kinds.map(k => (
              <button
                type="button"
                key={k}
                aria-pressed={kind === k}
                className={
                  'cursor-pointer border-b-2 px-2.5 py-2 font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ' +
                  (kind === k
                    ? 'border-accent-DEFAULT text-accent-DEFAULT'
                    : 'border-transparent hover:bg-neutral-100 dark:hover:bg-neutral-800')
                }
                onClick={() => {
                  setSearch('')
                  setSaved(undefined)
                  setCapture(undefined)
                  setKind(k)
                }}
              >
                {t('workshop.catalog.' + k)}
              </button>
            ))}
          </div>
          {saved && (
            <p role="status" className="text-emerald-700 dark:text-emerald-300">
              {t(saved.removed ? 'workshop.catalog.savedRemoval' : 'workshop.catalog.saved', { name: saved.name })}
            </p>
          )}
          {isError ? (
            <LoadFailed
              onRetry={async () => {
                if ((await refetch()).isSuccess) setVerified(revision)
              }}
            />
          ) : !ready || !schema ? (
            <Loading text={t('common.loading')} rows={6} />
          ) : (
            <fieldset disabled={pending} className="min-w-0 space-y-4">
              {capture ? (
                <Capture
                  draft={capture}
                  onDraft={setCapture}
                  onCancel={() => setCapture(undefined)}
                  definitions={definitions}
                  onPromote={(row, field) => {
                    const { draft, key } = promote(own, row, field)
                    begin({ kind: 'attributes', key }, draft, {
                      promoted: { type: row.typeKey, name: row.name },
                      touched: true,
                    })
                  }}
                  equipment={equipment}
                  inventory={inventory}
                  onCreate={templates => add(templates, true)}
                  schema={schema}
                />
              ) : (
                <>
                  <p className={'max-w-prose ' + mutedClass}>{t('workshop.catalog.effect.' + kind)}</p>
                  <div className="flex flex-wrap items-center gap-2">
                    <div className="min-w-0 grow">
                      <input
                        type="search"
                        className={inputClass}
                        placeholder={t('workshop.catalog.search')}
                        aria-label={t('workshop.catalog.search')}
                        value={search}
                        onChange={e => setSearch(e.target.value)}
                      />
                    </div>
                    {kind === 'componentTypes' && (
                      <div className="min-w-0">
                        <select
                          className={inputClass}
                          aria-label={t('workshop.partUsage.label')}
                          value={usage}
                          onChange={event => setUsage(event.target.value as PartUsage | '')}
                        >
                          <option value="">{t('workshop.partUsage.all')}</option>
                          {partUsages.map(value => (
                            <option key={value} value={value}>
                              {t(`workshop.partUsage.${value}`)}
                            </option>
                          ))}
                        </select>
                      </div>
                    )}
                    {kind === 'templates' && rows.length > 0 && (
                      <button type="button" className={secondaryClass} onClick={startCapture}>
                        {t('workshop.catalog.fromInventory')}
                      </button>
                    )}
                    <button type="button" className={primaryClass} onClick={() => add([createEntry(kind)])}>
                      <Plus className="size-4" aria-hidden />
                      {t('workshop.catalog.new.' + kind)}
                    </button>
                  </div>
                  {!list.length && <p>{t('gearPages.form.noMatches')}</p>}
                  {[true, false].map(personal => {
                    const rows = list.filter(item => !!isOwn(item) === personal)
                    const renderItem = (item: Named, depth: number) => {
                      const description = listId + item.key
                      const template = kind === 'templates' ? (item as Template) : undefined
                      const extended = hasOverride(item)
                      const editable =
                        personal ||
                        (kind !== 'templates' &&
                          (kind !== 'attributes' || ('optionSetKey' in item && item.optionSetKey)))
                      return (
                        <li
                          key={item.key}
                          ref={saved?.key === item.key ? latest : undefined}
                          tabIndex={saved?.key === item.key ? -1 : undefined}
                          className="min-w-0 space-y-2 rounded py-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                          style={depth ? { paddingInlineStart: `${depth * 1.5}rem` } : undefined}
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="min-w-0">
                              <span id={description} className="inline-flex items-center gap-1.5 font-medium">
                                {PartIcon && kind === 'componentTypes' && <PartIcon typeKey={item.key} types={icons} />}
                                {title(item, language)}
                              </span>
                              {extended && (
                                <span className={'ml-2 ' + mutedClass}>{t('workshop.catalog.extended')}</span>
                              )}
                              {'valueType' in item && (
                                <p className={mutedClass}>
                                  {fieldFormat(schema, item, language, t)}
                                  {!!example(item) && ` · ${t('workshop.catalog.example', { value: example(item) })}`}
                                </p>
                              )}
                              {usageOf && (
                                <p className={mutedClass}>
                                  {t('workshop.catalog.usage.label')}: {usageText(usageOf(item.key), t)}
                                </p>
                              )}
                            </div>
                            <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                              {template && (
                                <button
                                  type="button"
                                  className={linkButtonClass}
                                  aria-describedby={description}
                                  onClick={() => add([copyTemplate(template)])}
                                >
                                  <Copy className="size-4" aria-hidden />
                                  {t(personal ? 'workshop.catalog.duplicate' : 'workshop.catalog.copy')}
                                </button>
                              )}
                              {editable && (
                                <button
                                  type="button"
                                  className={linkButtonClass}
                                  aria-describedby={description}
                                  onClick={() => begin({ kind, key: item.key }, own)}
                                >
                                  {t(personal ? 'gearPages.actions.edit' : 'workshop.catalog.extend')}
                                </button>
                              )}
                              {template && onApply && (
                                <button
                                  type="button"
                                  className={secondaryClass}
                                  aria-describedby={description}
                                  onClick={() => onApply(template)}
                                >
                                  {t('workshop.catalog.apply')}
                                </button>
                              )}
                              {(personal || extended) && (
                                <button
                                  type="button"
                                  className={danger}
                                  aria-describedby={description}
                                  onClick={() => remove(item)}
                                >
                                  {t(personal ? 'gearPages.actions.remove' : 'workshop.catalog.reset')}
                                </button>
                              )}
                            </div>
                          </div>
                          {template && (
                            <Section
                              title={t('workshop.catalog.positions')}
                              summary={String(template.slots?.length ?? 0)}
                              lazy
                            >
                              <Positions template={template} schema={schema} icons={icons} PartIcon={PartIcon} />
                            </Section>
                          )}
                          {kind === 'componentTypes' && <TypeFacts schema={schema} typeKey={item.key} />}
                        </li>
                      )
                    }
                    return rows.length ? (
                      <div key={String(personal)}>
                        <h3 className="mb-1 text-base font-semibold">
                          {t(personal ? 'workshop.catalog.personal' : 'workshop.catalog.system')}
                        </h3>
                        {kind === 'componentTypes' ? (
                          partTypeGroups(schema, rows as ComponentType[], language).map(group => (
                            <section key={group.key} className="mt-3 first:mt-0">
                              <h4 className={'mb-1 text-xs font-semibold uppercase tracking-wide ' + mutedClass}>
                                {partGroupLabel(group.group, names)}
                              </h4>
                              <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
                                {group.entries.map(entry => renderItem(entry.type, entry.depth))}
                              </ul>
                            </section>
                          ))
                        ) : (
                          <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
                            {rows.map(item => renderItem(item, 0))}
                          </ul>
                        )}
                      </div>
                    ) : null
                  })}
                </>
              )}
            </fieldset>
          )}
        </>
      )}
    </section>
  )
}
