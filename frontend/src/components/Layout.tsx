import { useLayoutEffect, useRef, useState } from 'react'
import { ChevronDown, Menu } from 'lucide-react'
import { DropdownMenu, DropdownMenuTrigger, DropdownMenuContent, DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { Link, NavLink, Outlet, useLocation, matchPath } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { useTheme } from '@/lib/theme'
import ImportHub from '@/components/ImportHub'
import ActiveJobsIndicator from '@/components/ActiveJobsIndicator'
import NotificationCenter from '@/components/NotificationCenter'
import { SkadiaLogo } from '@/components/SkadiaLogo'
import { EmailVerifiedBanner } from '@/components/EmailVerifiedBanner'
import UserMenu from '@/components/UserMenu'

const navItems = [
  { to: '/dashboard', key: 'dashboard' },
  { to: '/photos', key: 'photos' },
  { to: '/activities', key: 'activities' },
  { to: '/map', key: 'map' },
  { to: '/calendar', key: 'calendar' },
  { to: '/analytics', key: 'analytics' },
  { to: '/chat', key: 'assistant' },
  { to: '/routes', key: 'routes' },
  { to: '/segments', key: 'segments' },
  { to: '/imports', key: 'imports' },
  { to: '/workshop', key: 'workshop' },
  { to: '/settings', key: 'settings' },
]

function MainNavigation() {
  const { t } = useTranslation()
  const { pathname } = useLocation()
  const nav = useRef<HTMLElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const [visibleCount, setVisibleCount] = useState(0)
  const [menuOpen, setMenuOpen] = useState(false)

  useLayoutEffect(() => {
    const bar = nav.current
    const button = trigger.current
    if (!bar || !button) return

    // Keep every label measurable as fonts, locale and the jobs indicator change.
    const links = Array.from(bar.querySelectorAll('a'))
    const measure = () => {
      const gap = Number.parseFloat(getComputedStyle(bar).columnGap)
      const width = bar.getBoundingClientRect().width
      let used = 0
      const ends = links.map(link => {
        used += link.getBoundingClientRect().width + gap
        return used - gap
      })
      const available = width - button.getBoundingClientRect().width - gap
      const allFit = used - gap <= width
      if (allFit) setMenuOpen(false)
      setVisibleCount(allFit ? links.length : ends.filter(end => end <= available).length)
    }

    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    for (const element of [bar, button, ...links]) observer.observe(element)
    return () => observer.disconnect()
  }, [])

  const overflow = navItems.slice(visibleCount)
  const activeInMenu = overflow.some(({ to }) => matchPath({ path: to, end: false }, pathname))

  return (
    <nav ref={nav} className="relative flex min-w-8 flex-1 items-center gap-1 whitespace-nowrap">
      {navItems.map(({ to, key }, index) => (
        <NavLink
          key={to}
          to={to}
          className={({ isActive }) =>
            cn(
              'shrink-0 rounded-md px-2 py-1.5 text-sm font-medium transition-colors',
              index >= visibleCount && 'invisible absolute left-0',
              isActive
                ? 'bg-neutral-100 dark:bg-neutral-700 text-neutral-900 dark:text-neutral-100'
                : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800',
            )
          }
        >
          {t(`navigation.${key}`)}
        </NavLink>
      ))}
      <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen} modal={false}>
        <DropdownMenuTrigger
          ref={trigger}
          aria-label={t('navigation.more')}
          className={cn(
            'flex shrink-0 cursor-pointer items-center gap-1 rounded-md px-2 py-1.5 text-sm font-medium hover:bg-neutral-100 dark:hover:bg-neutral-800',
            overflow.length === 0 && 'invisible absolute left-0',
            activeInMenu ? 'bg-neutral-100 dark:bg-neutral-700' : 'text-neutral-500 dark:text-neutral-400',
          )}
        >
          <Menu className="size-4 sm:hidden" aria-hidden="true" />
          <span className="hidden sm:inline">{t('navigation.more')}</span>
          <ChevronDown className="hidden size-4 sm:block" aria-hidden="true" />
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="start"
          className="max-h-[var(--radix-dropdown-menu-content-available-height)] overflow-y-auto"
        >
          {overflow.map(({ to, key }) => (
            <DropdownMenuItem
              key={to}
              asChild
              className="py-2 text-sm aria-[current=page]:font-semibold aria-[current=page]:text-accent-DEFAULT"
            >
              <NavLink to={to}>{t(`navigation.${key}`)}</NavLink>
            </DropdownMenuItem>
          ))}
        </DropdownMenuContent>
      </DropdownMenu>
    </nav>
  )
}

export default function Layout() {
  const { t } = useTranslation()
  const { theme, toggle } = useTheme()

  return (
    <div className="min-h-screen bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100 flex flex-col">
      <header className="border-b border-neutral-200 dark:border-neutral-800 bg-white/90 dark:bg-neutral-900/80 backdrop-blur-sm sticky top-0 z-50">
        <div className="max-w-[96rem] mx-auto px-1 sm:px-4 h-14 flex items-center gap-1 sm:gap-2 xl:gap-3">
          <Link
            to="/dashboard"
            aria-label="skadia"
            className="flex shrink-0 items-center gap-2 rounded-md text-accent-DEFAULT hover:opacity-90 transition-opacity focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            <SkadiaLogo className="size-6 shrink-0" />
            <span className="font-bold text-lg tracking-tight max-[360px]:hidden">skadia</span>
          </Link>
          <MainNavigation />

          <ImportHub />

          <ActiveJobsIndicator />

          <NotificationCenter />

          <button
            onClick={toggle}
            aria-label={t('navigation.toggleColorScheme')}
            className="cursor-pointer p-2 rounded-lg text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
          >
            {theme === 'light' ? <MoonIcon /> : <SunIcon />}
          </button>

          <UserMenu />
        </div>
      </header>

      <EmailVerifiedBanner />

      <main className="flex-1 max-w-7xl mx-auto w-full px-4 py-6">
        <Outlet />
      </main>
    </div>
  )
}

function SunIcon() {
  return (
    <svg
      className="w-4 h-4"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41" />
    </svg>
  )
}

function MoonIcon() {
  return (
    <svg
      className="w-4 h-4"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z" />
    </svg>
  )
}
