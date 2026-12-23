import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { componentTypeAttributes } from '@/lib/gearSchemaHelpers'
import { Section } from '../editor/fields'
import { mutedClass } from '../controls'
import { fieldFormat } from '../editor/options'
import { useLabels } from './controls'
import { defaultsForType } from './defaults'

/** Read-only fields and default maintenance tasks a part type brings along, including inherited ones. */
export function TypeFacts({ schema, typeKey }: { schema: EffectiveGearSchema; typeKey: string }) {
  const { t, language, label, local } = useLabels()
  const fields = componentTypeAttributes(schema, typeKey)
  const tasks = defaultsForType(schema, typeKey).tasks ?? []
  if (!fields.length && !tasks.length) return null
  return (
    <Section
      title={t('workshop.catalog.typeFacts')}
      summary={`${t('workshop.catalog.typeFactsFields', { count: fields.length })} · ${t('workshop.catalog.typeFactsTasks', { count: tasks.length })}`}
    >
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="min-w-0 space-y-1">
          <h5 className="font-medium">{t('workshop.catalog.typeFields')}</h5>
          {fields.length ? (
            <ul className="list-inside list-disc">
              {fields.map(field => (
                <li key={field.key}>
                  {label(field)}: <span className={mutedClass}>{fieldFormat(schema, field, language, t)}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className={mutedClass}>{t('workshop.catalog.noTypeFields')}</p>
          )}
        </div>
        <div className="min-w-0 space-y-1">
          <h5 className="font-medium">{t('workshop.catalog.typeTasks')}</h5>
          {tasks.length ? (
            <ul className="list-inside list-disc">
              {tasks.map(task => (
                <li key={task.key}>{local(task.labels) || task.key}</li>
              ))}
            </ul>
          ) : (
            <p className={mutedClass}>{t('workshop.catalog.noTypeTasks')}</p>
          )}
        </div>
      </div>
    </Section>
  )
}
