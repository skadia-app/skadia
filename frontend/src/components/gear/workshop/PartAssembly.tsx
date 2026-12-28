import { ChevronRight, PackageOpen, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import type { ComponentType, WorkshopTemplate } from '@/lib/generatedGearSchema'
import { bikeFamilyOf } from './editor/catalog'
import type { AssemblySetup } from './partFields'
import { bikeMountPositionLabel } from './partPresentation'
import { ReadState } from './readState'
import { PartIcon } from './PartIcon'
import { inlineLinkClass } from './controls'

export interface PartAssemblyProps {
  /** The parts mounted in this assembly. */
  mounted: readonly WorkshopRow[]
  pending: boolean
  onRetry?: () => void
  setups: readonly AssemblySetup[]
  types: ReadonlyMap<string, ComponentType>
  /** The assembly's layout, including its own slot names. */
  template?: WorkshopTemplate
  onSelectPart?: (partId: string) => void
  /** Mounts a stored part in this assembly. */
  onAttach?: () => void
  /** Adds a new part with this assembly as its place. */
  onCreate?: () => void
}

/** Parts mounted in an assembly, e.g. tire, rim tape and sealant of a wheel. */
export function PartAssembly({
  mounted,
  pending,
  onRetry,
  setups,
  types,
  template,
  onSelectPart,
  onAttach,
  onCreate,
}: PartAssemblyProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  return (
    <section
      className="space-y-1 rounded-lg bg-neutral-50 p-3 dark:bg-neutral-800/50"
      aria-label={t('workshop.parts.assembly.title')}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold">
          {setups.length ? setups.map(setup => setup.value).join(' · ') : t('workshop.parts.assembly.title')}
        </h3>
        <div className="flex flex-wrap gap-3">
          {onAttach && (
            <button
              type="button"
              className={`inline-flex items-center gap-1 text-sm ${inlineLinkClass}`}
              onClick={onAttach}
            >
              <PackageOpen className="size-4" aria-hidden="true" />
              {t('workshop.parts.assembly.attachStored')}
            </button>
          )}
          {onCreate && (
            <button
              type="button"
              className={`inline-flex items-center gap-1 text-sm ${inlineLinkClass}`}
              onClick={onCreate}
            >
              <Plus className="size-4" aria-hidden="true" />
              {t('workshop.parts.assembly.createNew')}
            </button>
          )}
        </div>
      </div>
      {pending || onRetry ? (
        <ReadState pending={pending} failed={!!onRetry} onRetry={onRetry} />
      ) : mounted.length ? (
        <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
          {mounted.map(child => {
            const unknownSide = bikeFamilyOf(schema, child) === 'shift_lever'
            // These rows come from the assembly snapshot at the displayed date.
            const location = child.at
            const position =
              (location.bikePosition || unknownSide) &&
              bikeMountPositionLabel(location, template, language, schema, unknownSide)
            const content = (
              <>
                <PartIcon typeKey={child.typeKey} types={types} size={28} illustrated className="shrink-0" />
                <span className="min-w-0 flex-1 wrap-anywhere">
                  {child.name}
                  {position && <span className="block text-xs text-neutral-600 dark:text-neutral-400">{position}</span>}
                </span>
                {onSelectPart && <ChevronRight className="size-4 shrink-0" aria-hidden="true" />}
              </>
            )
            return (
              <li key={child.target.id}>
                {onSelectPart ? (
                  <button
                    type="button"
                    className="flex w-full cursor-pointer items-center gap-2 rounded py-2 text-start text-sm hover:text-accent-DEFAULT focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                    onClick={() => onSelectPart(child.target.id)}
                  >
                    {content}
                  </button>
                ) : (
                  <div className="flex items-center gap-2 py-2 text-sm">{content}</div>
                )}
              </li>
            )
          })}
        </ul>
      ) : (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.parts.assembly.empty')}</p>
      )}
    </section>
  )
}
