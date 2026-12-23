import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useAccountMapViewport } from '@/hooks/useAccountMapViewport'
import { useCurrentUserId, ANONYMOUS_USER_ID } from '@/providers/UserProvider'
import { Spinner } from '@/components/ui/Spinner'
import { formArea, layerFormValues, type MapLayerForm } from '@/lib/mapLayerForm'
import { testTileAddress, testTileFor, type TestedTiles, type TileTestResult } from '@/lib/tileTest'
import {
  changedTileTemplateError,
  hasTileZoomRange,
  type TileSourceChoice,
  type TileTemplateErrorCode,
  translateTileTemplate,
} from '@/lib/tileTemplate'
import { cn } from '@/lib/utils'

const WMS_EXAMPLE =
  'https://example.com/wms?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=relief&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=true'

function failureText(result: Exclude<TileTestResult, { kind: 'image' }>, hasArea: boolean, t: TFunction): string {
  switch (result.kind) {
    case 'no_tile':
      return t(hasArea ? 'mapLayers.address.testNoTileArea' : 'mapLayers.address.testNoTile', {
        status: result.status,
        z: result.tile.z,
      })
    case 'server_error':
      return t('mapLayers.address.testServerError', { status: result.status })
    case 'refused':
      return t('mapLayers.address.testRefused', { status: result.status })
    case 'no_image': {
      const { contentType } = result
      if (!contentType) return t('mapLayers.address.testNoImageUnknown')
      return contentType.toLowerCase().startsWith('image/')
        ? t('mapLayers.address.testImageFormat', { contentType })
        : t('mapLayers.address.testNoImage', { contentType })
    }
    case 'unreachable':
      return t('mapLayers.address.testUnreachable')
    case 'no_answer':
      return t('mapLayers.address.testNoAnswer')
    case 'busy':
      return t('mapLayers.address.testBusy')
    case 'certificate':
      return t('mapLayers.address.testCertificate')
    case 'no_https':
      return t('mapLayers.address.testNoHttps')
    case 'redirect':
      return t('mapLayers.address.testRedirect')
    case 'too_large':
      return t('mapLayers.address.testTooLarge')
    case 'not_allowed':
      return t('mapLayers.saveErrors.proxy_target_not_allowed')
    case 'blocked':
      return t('mapLayers.saveErrors.proxy_target_blocked')
    case 'secret_missing':
      return t('mapLayers.address.testSecretMissing')
    case 'secret_unreadable':
      return t('mapLayers.address.testSecretUnreadable')
    case 'skadia_unreachable':
      return t('mapLayers.address.testSkadiaUnreachable')
  }
}

function TestImage({ image, alt }: { image: Blob; alt: string }) {
  const [src, setSrc] = useState<string>()
  useEffect(() => {
    const url = URL.createObjectURL(image)
    setSrc(url)
    return () => URL.revokeObjectURL(url)
  }, [image])
  return (
    src && (
      <img
        src={src}
        alt={alt}
        className="h-24 w-24 shrink-0 rounded-md border border-neutral-200 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800"
      />
    )
  )
}

interface AddressTestProps {
  /** Null while there is none that can be tested. */
  address: string | null
  tiles: TestedTiles
  /** Says why the test is not possible yet. */
  hint?: string
}

/** Button that loads one tile and shows it, or why it did not load. Never blocks saving. */
function AddressTest({ address, tiles, hint }: AddressTestProps) {
  const { t } = useTranslation()
  const hintId = useId()
  // What a result belongs to: a changed address, zoom range, size or area
  // starts without one. The button stays the same element, because a click on it
  // first leaves the address field, which can change address and zoom range.
  const subject = JSON.stringify([address, tiles])
  const [test, setTest] = useState<{ subject: string; result: TileTestResult | null } | null>(null)
  const current = test?.subject === subject ? test : null
  const result = current?.result
  const running = current !== null && current.result === null
  const abort = useRef<AbortController | null>(null)
  useEffect(
    () => () => {
      abort.current?.abort()
      // A stopped test has no result; without this it would still count as
      // running when the same address is entered again.
      setTest(null)
    },
    [subject],
  )

  async function run() {
    if (running || address === null) return
    const tile = testTileFor(address, tiles)
    if (tile === null) return
    const controller = new AbortController()
    abort.current = controller
    setTest({ subject, result: null })
    const next = await testTileAddress(address, tile, tiles.tileSize, controller.signal)
    if (controller.signal.aborted) return
    setTest({ subject, result: next })
  }

  return (
    <div>
      <button
        type="button"
        onClick={() => void run()}
        disabled={address === null || !hasTileZoomRange(address, tiles.minZoom, tiles.maxZoom)}
        aria-describedby={hint ? hintId : undefined}
        // Stays focusable, so the keyboard position is kept during the test.
        aria-disabled={running}
        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed aria-disabled:opacity-50 aria-disabled:cursor-not-allowed transition-colors cursor-pointer"
      >
        {running && <Spinner className="h-3.5 w-3.5" />}
        {t('mapLayers.address.test')}
      </button>
      <p className="mt-2 text-xs text-neutral-500 dark:text-neutral-400">{t('mapLayers.address.testPrivacy')}</p>
      {hint && (
        <p id={hintId} className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
          {hint}
        </p>
      )}
      <div role="status" className="mt-2 empty:mt-0 flex items-start gap-3 text-xs">
        {running && <p className="text-neutral-600 dark:text-neutral-300">{t('mapLayers.address.testRunning')}</p>}
        {result?.kind === 'image' && (
          <>
            <TestImage image={result.image} alt={t('mapLayers.address.testImageAlt')} />
            <p className="text-neutral-600 dark:text-neutral-300">
              {t(tiles.area ? 'mapLayers.address.testImageArea' : 'mapLayers.address.testImage', { ...result.tile })}
            </p>
          </>
        )}
        {result && result.kind !== 'image' && (
          <p className="text-amber-700 dark:text-amber-300 break-words min-w-0">
            {failureText(result, tiles.area !== null, t)}
          </p>
        )}
      </div>
    </div>
  )
}

interface MapAddressUpdate {
  url_template: string
  min_zoom?: string
  max_zoom?: string
}

interface MapAddressFieldProps {
  id: string
  label: string
  form: MapLayerForm
  /** The layer as it is stored; null or undefined for a new one. */
  stored?: TileSourceChoice | null
  /**
   * Address of the tiles when the Skadia server loads them. It has only the
   * stored layer, so null while that is not what the form says.
   */
  proxiedTiles?: string | null
  /** Id of the text that says why this address cannot be changed. It can still be tested. */
  fixedHint?: string
  onChange: (update: MapAddressUpdate) => void
}

/**
 * Input that edits an address in place. Translating it then would move the
 * cursor to the end and undo what the user just undid.
 */
const EDITING_INPUT = /^(?:insertText|insertCompositionText|delete|history)/

/** Whether another choice in the form can have made an address wrong that nobody has just entered. */
const isWrongByChoice = (
  error: TileTemplateErrorCode | null,
  form: MapLayerForm,
  stored: TileSourceChoice | null | undefined,
): boolean =>
  error === 'time_requires_direct_overlay' ||
  (stored != null && stored.proxy_through_backend !== form.proxy_through_backend)

/** Time without a key press after which an unfinished address is explained. */
export const ADDRESS_ERROR_DELAY_MS = 700

/**
 * Tile address of a map layer form: turns common other notations into the one
 * Skadia uses, explains an address that cannot be saved and tests it.
 */
export default function MapAddressField({
  id,
  label,
  form,
  stored,
  proxiedTiles = null,
  fixedHint,
  onChange,
}: MapAddressFieldProps) {
  const { t } = useTranslation()
  const address = form.url_template
  const storedAddress = stored?.url_template
  const values = layerFormValues(form, storedAddress)
  const proxied = form.proxy_through_backend
  const tiles: TestedTiles = {
    minZoom: values.min_zoom,
    maxZoom: values.max_zoom,
    tileSize: form.tile_size,
    area: formArea(form).area,
  }
  const userId = useCurrentUserId()
  // An explicit valid area selects its own tile without loading the account camera.
  const viewportReady = useAccountMapViewport(tiles.area !== null || userId === ANONYMOUS_USER_ID ? undefined : userId)
  const error = changedTileTemplateError(form, stored)
  const empty = address.trim() === ''
  const choiceChanged = isWrongByChoice(error, form, stored)
  // Clicking the test button also leaves the field, which translates the address.
  const usable = empty || error !== null ? null : (values.url_template ?? null)
  const tested = proxied ? proxiedTiles : usable
  // The address the message is about. It follows the entered one after a pause
  // or when the field is left, so half an address is not reported as wrong.
  const [explained, setExplained] = useState<string | null>(null)
  const pause = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(pause.current), [])

  function explain(value: string) {
    clearTimeout(pause.current)
    setExplained(value)
  }

  function problem(): string | null {
    const about = explained ?? (choiceChanged ? address : null)
    if (about === null || (!empty && error === null)) return null
    if (about.trim() === '') return empty ? required : null
    const code = changedTileTemplateError({ ...form, url_template: about }, stored)
    if (code === null) return null
    // In other notations {s} is also the south of an extent.
    const serverList = about.includes('{s}') && !about.includes('{w}')
    return serverList ? t('mapLayers.address.serverHint') : t(`mapLayers.addressErrors.${code}`)
  }
  const required = t('components.userCustomLayers.validation.urlRequired')
  const shownProblem = problem()

  /** Takes over an address in Skadia's own notation and returns it. */
  function translate(value: string): string {
    const { template, minZoom: min, maxZoom: max } = translateTileTemplate(value)
    onChange({
      url_template: template,
      ...(min !== undefined && { min_zoom: String(min) }),
      ...(max !== undefined && { max_zoom: String(max) }),
    })
    return template
  }

  function enter(value: string, inputType: string | undefined) {
    let entered = value
    if (EDITING_INPUT.test(inputType ?? '')) onChange({ url_template: value })
    else entered = translate(value)
    clearTimeout(pause.current)
    // Leaving the field translates the address, so only what then remains is wrong.
    pause.current = setTimeout(() => setExplained(translateTileTemplate(entered).template), ADDRESS_ERROR_DELAY_MS)
  }

  function leave() {
    const unchanged = address === storedAddress || translateTileTemplate(address).template === address
    explain(unchanged ? address : translate(address))
  }

  return (
    <div className="space-y-2">
      <label htmlFor={id} className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {label}
      </label>
      <div>
        <input
          id={id}
          type="url"
          value={address}
          onChange={e => enter(e.target.value, (e.nativeEvent as InputEvent).inputType)}
          onBlur={leave}
          placeholder="https://example.com/{z}/{x}/{y}.png"
          aria-invalid={shownProblem !== null}
          disabled={fixedHint !== undefined}
          aria-describedby={fixedHint ?? `${id}-error`}
          className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50"
        />
        <p
          id={`${id}-error`}
          role="status"
          className={cn(
            'mt-1 empty:mt-0 text-xs break-words',
            shownProblem ? 'text-red-500 dark:text-red-400' : 'text-neutral-500 dark:text-neutral-400',
          )}
        >
          {/* An untouched field says why the form cannot be saved yet. */}
          {shownProblem ?? (empty && explained === null ? required : null)}
        </p>
      </div>
      <details className="text-xs text-neutral-500 dark:text-neutral-400">
        <summary className="cursor-pointer">{t('mapLayers.address.helpTitle')}</summary>
        <div className="mt-1 space-y-1">
          <p>{t('mapLayers.address.helpTiles')}</p>
          <p>{t('mapLayers.address.helpWms')}</p>
          <code className="block break-all text-neutral-700 dark:text-neutral-300">{WMS_EXAMPLE}</code>
          <p>{t('mapLayers.address.helpTime')}</p>
        </div>
      </details>
      <AddressTest
        address={viewportReady ? tested : null}
        tiles={tiles}
        hint={proxied && tested === null ? t('mapLayers.address.testSaveFirst') : undefined}
      />
    </div>
  )
}
