import { useTranslation } from 'react-i18next'

const LINK =
  'cursor-pointer text-sm text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50'

/** A list that could not be loaded, with another try. */
export function LoadError({
  text,
  query,
}: {
  text: string
  query: { refetch: () => Promise<unknown>; isFetching: boolean }
}) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-wrap items-center gap-3">
      <p role="alert" className="text-sm text-red-500 dark:text-red-400">
        {text}
      </p>
      <button type="button" onClick={() => void query.refetch()} disabled={query.isFetching} className={LINK}>
        {t('common.retry')}
      </button>
    </div>
  )
}

export function ShowMore({
  label,
  query,
}: {
  label: string
  query: { fetchNextPage: () => Promise<unknown>; hasNextPage: boolean; isFetchingNextPage: boolean }
}) {
  if (!query.hasNextPage) return null
  return (
    <button
      type="button"
      onClick={() => void query.fetchNextPage()}
      disabled={query.isFetchingNextPage}
      className={LINK}
    >
      {label}
    </button>
  )
}
