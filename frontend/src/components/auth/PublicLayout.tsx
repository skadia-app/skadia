import { Moon, Sun } from 'lucide-react'
import { Link, Outlet, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { isLicensesPath, LICENSES_PATH } from '@/lib/publicPaths'
import { SourceLink } from '@/components/SourceLink'
import PublicLanguageSelector from '@/components/auth/PublicLanguageSelector'
import { useTheme } from '@/lib/theme'

/** Layout route for pages reachable without a session; adds language and theme controls. */
export default function PublicLayout() {
  const { t } = useTranslation()
  const licenses = isLicensesPath(useLocation().pathname)
  const { theme, toggle } = useTheme()

  return (
    <div className="grid min-h-screen grid-rows-[auto_1fr] bg-white dark:bg-neutral-950 [&>div]:min-h-auto [&>div]:py-8">
      <header className="flex flex-wrap items-center justify-between gap-3 px-4 pt-4">
        <nav className="flex flex-wrap gap-x-4 gap-y-2 text-sm font-medium">
          {licenses ? (
            <Link to="/login" className="text-accent-DEFAULT hover:underline">
              {t('auth.common.toLogin')}
            </Link>
          ) : (
            <>
              <Link to={LICENSES_PATH} className="text-accent-DEFAULT hover:underline">
                {t('about.licenses')}
              </Link>
              <SourceLink />
            </>
          )}
        </nav>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={toggle}
            aria-label={t('navigation.toggleColorScheme')}
            title={t('navigation.toggleColorScheme')}
            className="flex h-8 w-8 cursor-pointer items-center justify-center rounded-md text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            {theme === 'light' ? (
              <Moon className="h-4 w-4" aria-hidden="true" />
            ) : (
              <Sun className="h-4 w-4" aria-hidden="true" />
            )}
          </button>
          <PublicLanguageSelector localOnly={licenses} />
        </div>
      </header>
      <Outlet />
    </div>
  )
}
