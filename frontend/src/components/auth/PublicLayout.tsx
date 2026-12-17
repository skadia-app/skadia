import { Moon, Sun } from 'lucide-react'
import { Outlet } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import PublicLanguageSelector from '@/components/auth/PublicLanguageSelector'
import { useTheme } from '@/lib/theme'

/** Layout route for pages reachable without a session; adds language and theme controls. */
export default function PublicLayout() {
  const { t } = useTranslation()
  const { theme, toggle } = useTheme()

  return (
    <div className="relative bg-white dark:bg-neutral-950">
      <div className="flex items-center justify-end gap-2 px-4 pt-4 sm:absolute sm:right-4 sm:top-4 sm:z-10 sm:p-0">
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
        <PublicLanguageSelector />
      </div>
      <Outlet />
    </div>
  )
}
