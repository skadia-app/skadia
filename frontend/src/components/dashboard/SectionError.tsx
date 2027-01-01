import { useTranslation } from 'react-i18next'

/** One sentence in place of what could not be loaded, and the way to try again. */
export function SectionError({ message, onRetry }: { message: string; onRetry: () => void }) {
  const { t } = useTranslation()
  return (
    <p role="alert" className="text-sm text-neutral-600 dark:text-neutral-400">
      {message}{' '}
      <button
        type="button"
        onClick={onRetry}
        className="cursor-pointer font-medium text-accent-600 hover:underline dark:text-accent-400"
      >
        {t('dashboardPage.reload')}
      </button>
    </p>
  )
}

interface Source {
  /** The name of its message below dashboardPage.errors. */
  name: string
  query: { isError: boolean; data?: unknown; refetch: () => void }
}

/** The sources that have nothing to show because of an error. */
export function failedSources(sources: Source[]): Source[] {
  return sources.filter(({ query }) => query.isError && query.data === undefined)
}

/** One line for each source of a section that could not be loaded. */
export function SourceErrors({ sources }: { sources: Source[] }) {
  const { t } = useTranslation()
  return sources.map(({ name, query }) => (
    <div key={name} className="py-3">
      <SectionError message={t(`dashboardPage.errors.${name}`)} onRetry={query.refetch} />
    </div>
  ))
}
