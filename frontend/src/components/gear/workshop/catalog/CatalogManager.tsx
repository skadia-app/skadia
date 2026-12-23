import { useEffect, useState } from 'react'
import type { Attribute, ComponentType } from '@/lib/generatedGearSchema'
import type { WorkshopRow } from '@/api/workshop'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useGearSchemaQuery, type EffectiveGearSchema } from '@/lib/gearSchema'
import { isRemovedType, optionSetOptions, typesByKey } from '@/lib/gearSchemaHelpers'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { Section } from '../editor/fields'
import { inputClass, mutedClass, secondaryClass } from '../controls'
import { fieldFormat } from '../editor/options'
import { fieldValueText } from '../partFields'
import { useLabels } from './controls'
import { kinds, overridesOf, title, type Kind, type Named, type Icon, type Template } from './model'
import { type PartUsage, partGroup, partGroupLabel, partUsage, partUsages, severalSports } from '../partGroups'
import { partSearchTypes } from '../partTree'
import { partTypeGroups } from './typeGroups'
import { TypeFacts } from './TypeFacts'
import { positionFacts } from './facts'
import { usageIndex, usageText } from './usage'
import { LoadFailed, Loading } from '../readState'

export interface CatalogManagerProps {
  PartIcon?: Icon
  revision: string
  onApply?: (template: Template) => void
  pending?: boolean
  equipment?: readonly WorkshopRow[]
  inventory?: readonly WorkshopRow[]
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
function Catalog({ PartIcon, revision, onApply, pending, equipment = [], inventory = [] }: CatalogManagerProps) {
  const { t, language } = useLabels()
  const { data, refetch, isFetching, isError } = useGearSchemaQuery()
  const [verified, setVerified] = useState('')
  const [kind, setKind] = useState<Kind>('templates')
  const [search, setSearch] = useState('')
  const [usage, setUsage] = useState<PartUsage | ''>('')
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
  const ready = !!data && !!revision && verified === revision && !isFetching && !isError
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
  return (
    <section className="min-w-0 space-y-4 text-sm wrap-anywhere">
      <h2 className="text-xl font-semibold">{t('workshop.catalog.title')}</h2>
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
              setKind(k)
            }}
          >
            {t('workshop.catalog.' + k)}
          </button>
        ))}
      </div>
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
          </div>
          {!list.length && <p>{t('gearPages.form.noMatches')}</p>}
          {[true, false].map(personal => {
            const rows = list.filter(item => !!isOwn(item) === personal)
            const renderItem = (item: Named, depth: number) => {
              const template = kind === 'templates' ? (item as Template) : undefined
              const extended = hasOverride(item)
              return (
                <li
                  key={item.key}
                  className="min-w-0 space-y-2 py-3"
                  style={depth ? { paddingInlineStart: `${depth * 1.5}rem` } : undefined}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-0">
                      <span className="inline-flex items-center gap-1.5 font-medium">
                        {PartIcon && kind === 'componentTypes' && <PartIcon typeKey={item.key} types={icons} />}
                        {title(item, language)}
                      </span>
                      {extended && <span className={'ml-2 ' + mutedClass}>{t('workshop.catalog.extended')}</span>}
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
                      {template && onApply && (
                        <button type="button" className={secondaryClass} onClick={() => onApply(template)}>
                          {t('workshop.catalog.apply')}
                        </button>
                      )}
                    </div>
                  </div>
                  {template && (
                    <Section title={t('workshop.catalog.positions')} summary={String(template.slots?.length ?? 0)} lazy>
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
        </fieldset>
      )}
    </section>
  )
}
