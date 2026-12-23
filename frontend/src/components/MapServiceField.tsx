import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import type { MapLayerRole } from '@/api/mapLayers'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import { loadMapService, type MapServiceProblem, type MapServiceResult } from '@/lib/mapService'
import { serviceAddress } from '@/lib/mapServiceAddress'
import type { ChosenLayer, MapService } from '@/lib/serviceCapabilities'
import { changedTileTemplateError, tileServers } from '@/lib/tileTemplate'

const INPUT_CLASS =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT'
const TITLE_CLASS = 'text-sm font-medium text-neutral-700 dark:text-neutral-300'
const LABEL_CLASS = `block ${TITLE_CLASS}`
const BUTTON_CLASS =
  'inline-flex shrink-0 items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed aria-disabled:opacity-50 aria-disabled:cursor-not-allowed transition-colors cursor-pointer'

/** Most layers shown at once. Large services have thousands. */
const SHOWN_LAYERS = 100

/** Longest list that is shown without a search field. */
const SHORT_LIST = 8

/** Problems that leave the address of a layer as the way to add the map. */
const TRY_BY_HAND: readonly MapServiceProblem['kind'][] = ['unreachable', 'timeout', 'too_large', 'refused']

/** What came of asking the service. */
function Outcome({ result }: { result: MapServiceResult }) {
  const { t } = useTranslation()
  if ('service' in result) {
    const { title, layers } = result.service
    return <p>{t('mapService.found', { service: title, count: layers.length })}</p>
  }
  const { problem } = result
  return (
    <p className="text-amber-700 dark:text-amber-300">
      {t(`mapService.problems.${problem.kind}`, { ...problem })}{' '}
      {TRY_BY_HAND.includes(problem.kind) && t('mapService.manual')}
    </p>
  )
}

function Terms({ service }: { service: MapService }) {
  const { t } = useTranslation()
  const terms = [
    { label: t('mapService.fees'), text: service.fees },
    { label: t('mapService.access'), text: service.accessConstraints },
  ].filter(({ text }) => text)
  return (
    <div className="text-xs text-neutral-600 dark:text-neutral-300">
      <p className="font-medium">{t('mapService.terms')}</p>
      {terms.length === 0 && <p>{t('mapService.noTerms')}</p>}
      <dl className="max-h-32 overflow-y-auto break-words">
        {terms.map(({ label, text }) => (
          <div key={label}>
            <dt className="inline font-medium">{label}</dt> <dd className="inline">{text}</dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

interface LayerListProps {
  service: MapService
  chosen: ChosenLayer[]
  onChange: (chosen: ChosenLayer[]) => void
}

function LayerList({ service, chosen, onChange }: LayerListProps) {
  const { t } = useTranslation()
  const id = useId()
  const [query, setQuery] = useState('')
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  const matches = service.layers
    .map((layer, index) => ({ ...layer, index }))
    .filter(({ title, name, groups }) => {
      const text = [title, name, ...groups].join(' ').toLowerCase()
      return words.every(word => text.includes(word))
    })
  const single = service.layerLimit === 1
  const full = !single && chosen.length >= service.layerLimit
  const isChosen = (index: number) => chosen.some(({ layer }) => layer === index)

  function toggle(index: number) {
    if (isChosen(index)) onChange(chosen.filter(({ layer }) => layer !== index))
    else onChange([...(single ? [] : chosen), { layer: index, style: '' }])
  }

  return (
    <>
      {service.layers.length > SHORT_LIST && (
        <div className="space-y-1">
          <label htmlFor={`${id}-search`} className={LABEL_CLASS}>
            {t('mapService.search')}
          </label>
          <input
            id={`${id}-search`}
            type="search"
            value={query}
            onChange={e => setQuery(e.target.value)}
            className={INPUT_CLASS}
          />
        </div>
      )}
      {/* A fieldset otherwise grows with its longest word. */}
      <fieldset className="min-w-0">
        <legend className="sr-only">{t('mapService.layers')}</legend>
        <ul className="max-h-60 overflow-y-auto rounded-md border border-neutral-200 dark:border-neutral-700 divide-y divide-neutral-100 dark:divide-neutral-800">
          {matches.slice(0, SHOWN_LAYERS).map(layer => {
            const { index } = layer
            const disabled = layer.problem !== null || (full && !isChosen(index))
            return (
              <li key={index}>
                <label
                  className={`flex items-start gap-2 px-3 py-1.5 text-sm ${disabled ? 'cursor-not-allowed' : 'cursor-pointer'}`}
                >
                  <input
                    type={single ? 'radio' : 'checkbox'}
                    name={single ? `${id}-layer` : undefined}
                    checked={isChosen(index)}
                    disabled={disabled}
                    onChange={() => toggle(index)}
                    aria-describedby={`${id}-${index}`}
                    className="mt-1 accent-accent-DEFAULT"
                  />
                  <span className="min-w-0 break-words">
                    <span
                      className={
                        disabled ? 'text-neutral-500 dark:text-neutral-400' : 'text-neutral-900 dark:text-neutral-100'
                      }
                    >
                      {layer.title}
                    </span>
                    <span id={`${id}-${index}`} className="block text-xs text-neutral-500 dark:text-neutral-400">
                      {[...layer.groups, layer.name].join(' › ')}
                      {layer.isGroup && <span className="block">{t('mapService.group')}</span>}
                      {layer.problem && (
                        <span className="block text-amber-700 dark:text-amber-300">
                          {t(`mapService.layerProblems.${layer.problem}`)}
                        </span>
                      )}
                    </span>
                  </span>
                </label>
              </li>
            )
          })}
        </ul>
      </fieldset>
      <p role="status" className="empty:mb-0 text-xs text-neutral-500 dark:text-neutral-400">
        {matches.length === 0 && t('mapService.noMatch')}
        {matches.length > SHOWN_LAYERS && t('mapService.more', { count: matches.length - SHOWN_LAYERS })}
      </p>
      {(single || full) && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('mapService.limit', { count: service.layerLimit })}
        </p>
      )}
    </>
  )
}

/** The chosen layers in the order in which they are drawn, also those the search hides. */
function ChosenLayers({ service, chosen, onChange, onEmpty }: LayerListProps & { onEmpty: () => void }) {
  const { t } = useTranslation()
  const id = useId()
  const list = useRef<HTMLOListElement>(null)

  /** The button that was used is gone afterwards, so the focus moves to a neighbour or to the address. */
  function remove(index: number) {
    const buttons = [...(list.current?.querySelectorAll('button') ?? [])]
    const next = buttons[index + 1] ?? buttons[index - 1]
    if (next) next.focus()
    else onEmpty()
    onChange(chosen.filter((_, i) => i !== index))
  }

  return (
    <div className="space-y-1">
      <p id={id} className={TITLE_CLASS}>
        {t('mapService.chosen', { count: chosen.length })}
      </p>
      <ol ref={list} aria-labelledby={id} className="space-y-2">
        {chosen.map((choice, index) => {
          const { title, styles } = service.layers[choice.layer]
          return (
            <li key={choice.layer} className="space-y-1 text-sm text-neutral-900 dark:text-neutral-100">
              <div className="flex items-baseline justify-between gap-2">
                <span className="min-w-0 break-words">{title}</span>
                <button
                  type="button"
                  onClick={() => remove(index)}
                  aria-label={t('mapService.removeLayer', { title })}
                  className="shrink-0 text-xs text-accent-DEFAULT hover:underline cursor-pointer"
                >
                  {t('mapService.remove')}
                </button>
              </div>
              {styles.length > 1 && (
                <select
                  aria-label={t('mapService.style', { title })}
                  value={choice.style}
                  onChange={e =>
                    onChange(chosen.map(other => (other === choice ? { ...other, style: e.target.value } : other)))
                  }
                  className={INPUT_CLASS}
                >
                  <option value="">{t('mapService.defaultStyle')}</option>
                  {styles.map(style => (
                    <option key={style.name} value={style.name}>
                      {style.title}
                    </option>
                  ))}
                </select>
              )}
            </li>
          )
        })}
      </ol>
    </div>
  )
}

interface FillFormProps {
  service: MapService
  /** Host of the entered address. */
  host: string | null
  chosen: ChosenLayer[]
  onFill: (form: MapLayerForm<'raster_tiles'>) => void
}

/** Asks how the map is used and fills the form, or says why the chosen layers cannot be saved. */
function FillForm({ service, host, chosen, onFill }: FillFormProps) {
  const { t } = useTranslation()
  const name = useId()
  const [choice, setChoice] = useState<MapLayerRole | null>(null)
  const role = choice ?? (chosen.some(({ layer }) => service.layers[layer].opaque) ? 'base' : 'overlay')
  const filled = service.form(chosen, role)
  const problem = filled && changedTileTemplateError(filled, null)
  const [imageHost] = filled ? tileServers(filled.url_template).map(server => new URL(server).host) : []
  return (
    <>
      <fieldset className="space-y-1">
        <legend className={TITLE_CLASS}>{t('mapService.role')}</legend>
        <div className="flex flex-wrap gap-x-4 gap-y-1">
          {(['overlay', 'base'] as const).map(value => (
            <label
              key={value}
              className="flex items-center gap-2 cursor-pointer text-sm text-neutral-700 dark:text-neutral-300"
            >
              <input
                type="radio"
                name={name}
                checked={role === value}
                onChange={() => setChoice(value)}
                className="accent-accent-DEFAULT"
              />
              {t(`components.userCustomLayers.roles.${value}`)}
            </label>
          ))}
        </div>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t(`components.userCustomLayers.roles.${role}Hint`)}
        </p>
      </fieldset>
      {imageHost && imageHost !== host && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('mapService.imageHost', { host: imageHost })}
        </p>
      )}
      <p role="status" className="empty:mb-0 text-xs text-red-500 dark:text-red-400">
        {filled === null && t('mapService.noCommonProjection')}
        {problem && t(`mapLayers.addressErrors.${problem}`)}
      </p>
      <button
        type="button"
        onClick={() => filled && onFill(filled)}
        disabled={filled === null || problem !== null}
        className={BUTTON_CLASS}
      >
        {t('mapService.apply')}
      </button>
    </>
  )
}

interface MapServiceFieldProps {
  id: string
  form: MapLayerForm
  onChange: (update: MapLayerForm<'raster_tiles'>) => void
}

/** Lists the layers of a map service and fills the form of a new layer with the chosen ones. */
export default function MapServiceField({ id, form, onChange }: MapServiceFieldProps) {
  const { t } = useTranslation()
  const [address, setAddress] = useState('')
  const [loading, setLoading] = useState(false)
  const [result, setResult] = useState<MapServiceResult | null>(null)
  const [chosen, setChosen] = useState<ChosenLayer[]>([])
  /** The address that was filled in. After the form is changed the note about it is gone. */
  const [applied, setApplied] = useState<string | null>(null)
  const abort = useRef<AbortController | null>(null)
  const addressField = useRef<HTMLInputElement>(null)
  const details = useRef<HTMLDetailsElement>(null)
  const summary = useRef<HTMLElement>(null)
  useEffect(() => () => abort.current?.abort(), [])

  const service = result && 'service' in result ? result.service : null

  /** Forgets the layers of the former address, also those still on their way. */
  function reset() {
    abort.current?.abort()
    setLoading(false)
    setResult(null)
    setChosen([])
  }

  async function load() {
    if (loading || address.trim() === '') return
    reset()
    const controller = new AbortController()
    abort.current = controller
    setLoading(true)
    const loaded = await loadMapService(address, controller.signal)
    if (loaded === null || controller.signal.aborted) return
    setLoading(false)
    setResult(loaded)
  }

  function fill(filled: MapLayerForm<'raster_tiles'>) {
    onChange(filled)
    setApplied(filled.url_template)
    if (details.current) details.current.open = false
    summary.current?.focus()
  }

  return (
    <div className="space-y-1">
      <details ref={details}>
        <summary ref={summary} className={`${TITLE_CLASS} cursor-pointer`}>
          {t('mapService.title')}
        </summary>
        <div className="mt-2 space-y-3 rounded-lg border border-neutral-200 dark:border-neutral-700 p-3">
          <div className="space-y-1">
            <label htmlFor={id} className={LABEL_CLASS}>
              {t('mapService.address')}
            </label>
            <div className="flex flex-wrap items-center gap-2">
              <input
                ref={addressField}
                id={id}
                type="url"
                value={address}
                onChange={e => {
                  setAddress(e.target.value)
                  reset()
                }}
                onKeyDown={e => {
                  if (e.key !== 'Enter') return
                  e.preventDefault()
                  void load()
                }}
                placeholder="https://example.com/wms"
                aria-describedby={`${id}-hint`}
                className={`${INPUT_CLASS} flex-1 basis-56`}
              />
              <button
                type="button"
                onClick={() => void load()}
                disabled={address.trim() === ''}
                aria-disabled={loading}
                className={BUTTON_CLASS}
              >
                {loading && <Spinner className="h-3.5 w-3.5" />}
                {t('mapService.load')}
              </button>
            </div>
            <p id={`${id}-hint`} className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('mapService.hint')}
            </p>
          </div>
          <div role="status" className="empty:mb-0 text-xs break-words text-neutral-600 dark:text-neutral-300">
            {loading && t('mapService.loading')}
            {result && <Outcome result={result} />}
          </div>
          {service && (
            <>
              <Terms service={service} />
              <LayerList service={service} chosen={chosen} onChange={setChosen} />
              {chosen.length > 0 && (
                <>
                  <ChosenLayers
                    service={service}
                    chosen={chosen}
                    onChange={setChosen}
                    onEmpty={() => addressField.current?.focus()}
                  />
                  <FillForm
                    service={service}
                    host={serviceAddress(address)?.host ?? null}
                    chosen={chosen}
                    onFill={fill}
                  />
                </>
              )}
            </>
          )}
        </div>
      </details>
      <p role="status" className="empty:mb-0 text-xs text-neutral-500 dark:text-neutral-400">
        {applied !== null &&
          form.url_template === applied &&
          t('mapService.applied', { test: t('mapLayers.address.test') })}
      </p>
    </div>
  )
}
