import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronRight } from 'lucide-react'
import { Spinner } from '@/components/ui/Spinner'
import { type ComponentNotice, fetchNotices } from '@/lib/thirdPartyNotices'

function Notice({ component }: { component: ComponentNotice }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <li>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="flex w-full cursor-pointer items-start gap-2 rounded-md py-3 text-left hover:bg-neutral-50 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:hover:bg-neutral-900"
      >
        <ChevronRight className={`mt-0.5 h-4 w-4 shrink-0 ${open ? 'rotate-90' : ''}`} aria-hidden />
        <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-3 gap-y-1">
          <span className="font-medium text-neutral-900 dark:text-neutral-100">{component.name}</span>
          {component.version && <span className="text-neutral-500 dark:text-neutral-400">{component.version}</span>}
          <span className="sm:ml-auto">{component.license}</span>
        </span>
      </button>
      {open && (
        <div className="space-y-3 pb-5 sm:pl-6">
          {component.carriers.length > 0 && <p>{t('about.usedIn', { carriers: component.carriers.join(', ') })}</p>}
          {component.source && (
            <a
              className="inline-block text-accent-DEFAULT hover:underline"
              href={component.source}
              target="_blank"
              rel="noreferrer"
            >
              {t('about.origin')}
            </a>
          )}
          {component.texts.map(({ hash, label, role, text }) => (
            <div key={JSON.stringify([hash, role, label])}>
              <h3 className="mb-1 font-medium">{label}</h3>
              <pre className="whitespace-pre-wrap rounded-lg bg-neutral-50 p-3 font-mono text-xs leading-relaxed dark:bg-neutral-900">
                {text}
              </pre>
            </div>
          ))}
        </div>
      )}
    </li>
  )
}

function NoticeSearch({ components }: { components: ComponentNotice[] }) {
  const { t } = useTranslation()
  const [search, setSearch] = useState('')
  const input = useRef<HTMLInputElement>(null)
  const term = search.trim().toLowerCase()
  const matches = components.filter(
    ({ name, license }) => name.toLowerCase().includes(term) || license.toLowerCase().includes(term),
  )
  return (
    <div>
      <div className="flex flex-wrap items-center gap-3">
        <input
          ref={input}
          type="search"
          aria-label={t('about.search')}
          placeholder={t('about.search')}
          value={search}
          onChange={event => setSearch(event.target.value)}
          autoComplete="off"
          className="min-w-0 flex-auto rounded-lg border border-neutral-300 bg-white px-3 py-2 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-900"
        />
        <span role="status">{t('about.matches', { count: matches.length })}</span>
      </div>
      {matches.length ? (
        <ul className="mt-3 divide-y divide-neutral-200 dark:divide-neutral-800">
          {matches.map(component => (
            <Notice key={component.id} component={component} />
          ))}
        </ul>
      ) : (
        <button
          type="button"
          className="mt-3 cursor-pointer text-accent-DEFAULT hover:underline"
          onClick={() => {
            setSearch('')
            input.current?.focus()
          }}
        >
          {t('about.reset')}
        </button>
      )}
    </div>
  )
}

export function ThirdPartyNotices({ url }: { url: string }) {
  const { t } = useTranslation()
  const [result, setResult] = useState<ComponentNotice[] | 'loading' | 'error'>('loading')
  const [attempt, setAttempt] = useState(0)

  // Keep the public request independent of session cache resets, including logout in another tab.
  useEffect(() => {
    const controller = new AbortController()
    void fetchNotices(url, controller.signal).then(
      notices => {
        if (!controller.signal.aborted) setResult(notices)
      },
      () => {
        if (!controller.signal.aborted) setResult('error')
      },
    )
    return () => controller.abort()
  }, [url, attempt])

  if (result === 'loading')
    return (
      <p role="status" className="flex items-center gap-2">
        <Spinner />
        {t('common.loading')}
      </p>
    )
  if (result === 'error') {
    return (
      <div role="alert" className="flex flex-wrap items-center gap-3">
        <p>{t('about.failed')}</p>
        <button
          type="button"
          className="cursor-pointer text-accent-DEFAULT hover:underline"
          onClick={() => {
            setResult('loading')
            setAttempt(attempt + 1)
          }}
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }
  return <NoticeSearch components={result} />
}
