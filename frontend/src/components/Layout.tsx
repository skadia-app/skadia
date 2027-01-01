import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ChevronDown, Menu, Moon, Plus, Settings, Sparkles, Sun } from 'lucide-react'
import { Link, matchPath, NavLink, Outlet, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import ActiveJobsIndicator from '@/components/ActiveJobsIndicator'
import { EmailVerifiedBanner } from '@/components/EmailVerifiedBanner'
import ErrorBoundary from '@/components/ErrorBoundary'
import HealthEntryDialog from '@/components/health/HealthEntryDialog'
import ImportHub from '@/components/ImportHub'
import NotificationCenter from '@/components/NotificationCenter'
import { SkadiaLogo } from '@/components/SkadiaLogo'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import UserMenu from '@/components/UserMenu'
import { useCapabilities } from '@/hooks/useCapabilities'
import { type CapabilityKey, featureAvailable } from '@/lib/deploymentCapabilities'
import { useTheme } from '@/lib/theme'
import { cn } from '@/lib/utils'
import { useUser } from '@/providers/UserProvider'

interface NavLinkItem {
  to: string
  labelKey: string
  end?: boolean
  requiredCapability?: CapabilityKey
}

const trainingItems: NavLinkItem[] = [
  { to: '/calendar', labelKey: 'navigation.calendar' },
  { to: '/segments', labelKey: 'navigation.segments' },
  { to: '/routes', labelKey: 'navigation.routes' },
  { to: '/photos', labelKey: 'navigation.photos' },
  { to: '/workshop/profile', labelKey: 'workshopOperations.workshop.sections.profileTitle' },
]

const workshopOverviewItem: NavLinkItem = {
  to: '/workshop',
  labelKey: 'navigation.workshopOverview',
  end: true,
}

const workshopItems: NavLinkItem[] = [
  { to: '/workshop/tags', labelKey: 'workshopOperations.workshop.sections.tagsTitle' },
  { to: '/workshop/rules', labelKey: 'workshopOperations.workshop.sections.rulesTitle' },
  { to: '/imports', labelKey: 'navigation.imports' },
  { to: '/workshop/reprocess', labelKey: 'workshopOperations.workshop.sections.reprocessTitle' },
  { to: '/workshop/tasks', labelKey: 'workshopOperations.workshop.sections.tasksTitle' },
  { to: '/workshop/fusion', labelKey: 'workshopOperations.workshop.sections.fusionTitle' },
  {
    to: '/workshop/document-review',
    labelKey: 'workshopOperations.workshop.sections.documentReviewTitle',
    requiredCapability: 'document_ml',
  },
]

const workshopSettingsItem: NavLinkItem = {
  to: '/settings',
  labelKey: 'workshopOperations.workshop.sections.settingsTitle',
}

const workshopAdminItem: NavLinkItem = {
  to: '/settings?tab=admin',
  labelKey: 'workshopOperations.workshop.sections.adminTitle',
}

const focusRingClass = 'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

const headerIconButtonClass = cn(
  'cursor-pointer p-2 rounded-lg text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors',
  focusRingClass,
)

const navLinkClass = (isActive: boolean) =>
  cn(
    'shrink-0 rounded-md px-2.5 py-1.5 text-sm font-medium transition-colors',
    focusRingClass,
    isActive
      ? 'bg-neutral-100 dark:bg-neutral-700 text-neutral-900 dark:text-neutral-100'
      : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800',
  )

const dropdownItemClass = 'py-2 text-sm aria-[current=page]:font-semibold aria-[current=page]:text-accent-DEFAULT'

function isNavItemActive(pathname: string, search: string, item: NavLinkItem): boolean {
  if (item.to === '/settings') {
    return pathname === '/settings' && new URLSearchParams(search).get('tab') !== 'admin'
  }
  if (item.to === '/settings?tab=admin') {
    return pathname === '/settings' && new URLSearchParams(search).get('tab') === 'admin'
  }
  return Boolean(matchPath({ path: item.to, end: item.end ?? false }, pathname))
}

function isAnyRouteActive(pathname: string, search: string, items: NavLinkItem[]) {
  return items.some(item => isNavItemActive(pathname, search, item))
}

function NavDropdown({
  label,
  active,
  primaryItem,
  items,
}: {
  label: string
  active: boolean
  primaryItem?: NavLinkItem
  items: NavLinkItem[]
}) {
  const { t } = useTranslation()
  const { pathname, search } = useLocation()
  const [open, setOpen] = useState(false)
  const containerRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const closeTimer = useRef<number | null>(null)
  const hoverOpenedAtRef = useRef(0)

  const cancelClose = () => {
    if (closeTimer.current !== null) {
      window.clearTimeout(closeTimer.current)
      closeTimer.current = null
    }
  }

  const closeMenu = () => {
    cancelClose()
    hoverOpenedAtRef.current = 0
    setOpen(false)
  }

  const handlePointerEnter = (e: React.PointerEvent) => {
    if (e.pointerType !== 'mouse') return
    cancelClose()
    if (!open) {
      hoverOpenedAtRef.current = Date.now()
      setOpen(true)
    }
  }

  const handlePointerLeave = (e: React.PointerEvent) => {
    if (e.pointerType !== 'mouse') return
    cancelClose()
    closeTimer.current = window.setTimeout(() => {
      closeTimer.current = null
      closeMenu()
    }, 150)
  }

  const handleTriggerClick = () => {
    cancelClose()
    if (open && hoverOpenedAtRef.current > 0 && Date.now() - hoverOpenedAtRef.current < 350) {
      // User hovered onto the trigger and clicked immediately; keep the menu open.
      hoverOpenedAtRef.current = 0
      return
    }
    hoverOpenedAtRef.current = 0
    setOpen(prev => !prev)
  }

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape' && open) {
      e.preventDefault()
      closeMenu()
      triggerRef.current?.focus()
      return
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      if (!open) {
        hoverOpenedAtRef.current = 0
        setOpen(true)
        requestAnimationFrame(() => {
          menuRef.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus()
        })
      } else {
        const menuItems = Array.from(menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])
        const idx = menuItems.findIndex(el => el === document.activeElement)
        menuItems[(idx + 1) % menuItems.length]?.focus()
      }
    } else if (e.key === 'ArrowUp' && open) {
      e.preventDefault()
      const menuItems = Array.from(menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])
      const idx = menuItems.findIndex(el => el === document.activeElement)
      menuItems[(idx <= 0 ? menuItems.length : idx) - 1]?.focus()
    }
  }

  const handleBlur = (e: React.FocusEvent) => {
    if (!containerRef.current?.contains(e.relatedTarget as Node | null)) {
      closeMenu()
    }
  }

  useEffect(() => {
    if (!open) return
    const handlePointerDownOutside = (event: PointerEvent) => {
      if (!containerRef.current?.contains(event.target as Node | null)) {
        closeMenu()
      }
    }
    document.addEventListener('pointerdown', handlePointerDownOutside)
    return () => document.removeEventListener('pointerdown', handlePointerDownOutside)
  }, [open])

  useEffect(() => cancelClose, [])

  const menuItemClass = cn(
    'flex items-center gap-2 rounded-sm px-3 py-2 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus:bg-neutral-100 dark:focus:bg-neutral-800 transition-colors cursor-pointer outline-none aria-[current=page]:font-semibold aria-[current=page]:text-accent-DEFAULT',
  )

  return (
    <div
      ref={containerRef}
      className="relative"
      onPointerEnter={handlePointerEnter}
      onPointerLeave={handlePointerLeave}
      onKeyDown={handleKeyDown}
      onBlur={handleBlur}
    >
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={handleTriggerClick}
        className={cn('flex cursor-pointer items-center gap-1', navLinkClass(active))}
      >
        <span>{label}</span>
        <ChevronDown className="size-3.5 opacity-70" aria-hidden="true" />
      </button>
      {open && (
        <div className="absolute left-0 top-full z-50 pt-1">
          <div
            ref={menuRef}
            role="menu"
            aria-label={label}
            className="min-w-[200px] max-h-[calc(100vh-4.5rem)] overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 py-1 shadow-lg"
          >
            {primaryItem && (
              <>
                <Link
                  role="menuitem"
                  to={primaryItem.to}
                  aria-current={isNavItemActive(pathname, search, primaryItem) ? 'page' : undefined}
                  onClick={closeMenu}
                  className={cn(menuItemClass, 'font-medium')}
                >
                  {t(primaryItem.labelKey)}
                </Link>
                <div role="separator" className="my-1 h-px bg-neutral-200 dark:bg-neutral-700" />
              </>
            )}
            {items.map(item => (
              <Link
                key={item.to}
                role="menuitem"
                to={item.to}
                aria-current={isNavItemActive(pathname, search, item) ? 'page' : undefined}
                onClick={closeMenu}
                className={menuItemClass}
              >
                {t(item.labelKey)}
              </Link>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

function MobileNavigation({ isAdmin, items }: { isAdmin: boolean; items: NavLinkItem[] }) {
  const { t } = useTranslation()
  const { pathname, search } = useLocation()

  return (
    <div className="flex flex-1 items-center xl:hidden">
      <DropdownMenu modal={false}>
        <DropdownMenuTrigger
          aria-label={t('navigation.openMenu')}
          className={cn(
            'flex cursor-pointer items-center gap-1 rounded-md p-2 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 hover:text-neutral-900 dark:hover:text-neutral-100 transition-colors',
            focusRingClass,
          )}
        >
          <Menu className="size-4" aria-hidden="true" />
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="start"
          className="max-h-[var(--radix-dropdown-menu-content-available-height)] min-w-[220px] overflow-y-auto"
        >
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/dashboard">{t('navigation.dashboard')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/map">{t('navigation.map')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/activities">{t('navigation.activities')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/analytics">{t('navigation.analytics')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/gear">{t('navigation.gear')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <NavLink to="/chat">{t('navigation.assistant')}</NavLink>
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          {trainingItems.map(item => (
            <DropdownMenuItem key={item.to} asChild className={dropdownItemClass}>
              <Link to={item.to} aria-current={isNavItemActive(pathname, search, item) ? 'page' : undefined}>
                {t(item.labelKey)}
              </Link>
            </DropdownMenuItem>
          ))}
          <DropdownMenuSeparator />
          <DropdownMenuItem asChild className={cn(dropdownItemClass, 'font-medium')}>
            <Link
              to={workshopOverviewItem.to}
              aria-current={isNavItemActive(pathname, search, workshopOverviewItem) ? 'page' : undefined}
            >
              {t(workshopOverviewItem.labelKey)}
            </Link>
          </DropdownMenuItem>
          {items.map(item => (
            <DropdownMenuItem key={item.to} asChild className={dropdownItemClass}>
              <Link to={item.to} aria-current={isNavItemActive(pathname, search, item) ? 'page' : undefined}>
                {t(item.labelKey)}
              </Link>
            </DropdownMenuItem>
          ))}
          <DropdownMenuSeparator />
          <DropdownMenuItem asChild className={dropdownItemClass}>
            <Link
              to={workshopSettingsItem.to}
              aria-current={isNavItemActive(pathname, search, workshopSettingsItem) ? 'page' : undefined}
            >
              {t(workshopSettingsItem.labelKey)}
            </Link>
          </DropdownMenuItem>
          {isAdmin && (
            <DropdownMenuItem asChild className={dropdownItemClass}>
              <Link
                to={workshopAdminItem.to}
                aria-current={isNavItemActive(pathname, search, workshopAdminItem) ? 'page' : undefined}
              >
                {t(workshopAdminItem.labelKey)}
              </Link>
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function MainNavigation() {
  const { t } = useTranslation()
  const { pathname, search } = useLocation()
  const { isAdmin } = useUser()
  const { data: capabilities } = useCapabilities()

  const filteredWorkshopItems = workshopItems.filter(
    item => !item.requiredCapability || featureAvailable(capabilities, item.requiredCapability),
  )

  const trainingActive = isAnyRouteActive(pathname, search, trainingItems)
  const workshopActive = isAnyRouteActive(pathname, search, [workshopOverviewItem, ...filteredWorkshopItems])

  const visibleWorkshopItems = isAdmin
    ? [...filteredWorkshopItems, workshopSettingsItem, workshopAdminItem]
    : [...filteredWorkshopItems, workshopSettingsItem]

  return (
    <>
      <MobileNavigation isAdmin={isAdmin} items={filteredWorkshopItems} />
      <nav className="hidden xl:flex flex-1 items-center gap-1 whitespace-nowrap">
        <NavLink to="/dashboard" className={({ isActive }) => navLinkClass(isActive)}>
          {t('navigation.dashboard')}
        </NavLink>
        <NavLink to="/map" className={({ isActive }) => navLinkClass(isActive)}>
          {t('navigation.map')}
        </NavLink>
        <NavLink to="/activities" className={({ isActive }) => navLinkClass(isActive)}>
          {t('navigation.activities')}
        </NavLink>
        <NavLink to="/analytics" className={({ isActive }) => navLinkClass(isActive)}>
          {t('navigation.analytics')}
        </NavLink>
        <NavDropdown label={t('navigation.training')} active={trainingActive} items={trainingItems} />
        <NavLink to="/gear" className={({ isActive }) => navLinkClass(isActive)}>
          {t('navigation.gear')}
        </NavLink>
        <NavDropdown
          label={t('navigation.workshop')}
          active={workshopActive}
          primaryItem={workshopOverviewItem}
          items={visibleWorkshopItems}
        />
      </nav>
    </>
  )
}

function HealthEntryButton() {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        aria-label={t('healthDialogs.title')}
        title={t('healthDialogs.title')}
        className={headerIconButtonClass}
      >
        <Plus className="w-4 h-4" aria-hidden="true" />
      </button>
      {/* The blurred header would confine a dialog rendered inside it. */}
      {open && createPortal(<HealthEntryDialog onClose={() => setOpen(false)} />, document.body)}
    </>
  )
}

// A page that fails to render must leave the header and its navigation in place.
function PageContent() {
  const { key } = useLocation()
  return (
    <ErrorBoundary resetKey={key}>
      <Outlet />
    </ErrorBoundary>
  )
}

export default function Layout() {
  const { t } = useTranslation()
  const { theme, toggle } = useTheme()

  return (
    <div className="min-h-screen bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100 flex flex-col">
      <header className="border-b border-neutral-200 dark:border-neutral-800 bg-white/90 dark:bg-neutral-900/80 backdrop-blur-sm sticky top-0 z-50">
        <div className="max-w-7xl mx-auto px-4 h-14 flex items-center gap-2 sm:gap-4">
          <Link
            to="/dashboard"
            aria-label="skadia"
            className={cn(
              'flex shrink-0 items-center gap-2 rounded-md text-accent-DEFAULT hover:opacity-90 transition-opacity',
              focusRingClass,
            )}
          >
            <SkadiaLogo className="size-6 shrink-0" />
            <span className="font-bold text-lg tracking-tight hidden sm:inline">skadia</span>
          </Link>
          <MainNavigation />

          <div className="flex shrink-0 items-center gap-1 sm:gap-1.5">
            <ImportHub />

            <HealthEntryButton />

            <ActiveJobsIndicator />

            <NotificationCenter />

            <NavLink
              to="/chat"
              aria-label={t('navigation.assistant')}
              title={t('navigation.assistant')}
              className={({ isActive }) =>
                cn(
                  'hidden sm:inline-flex p-2 rounded-lg transition-colors',
                  focusRingClass,
                  isActive
                    ? 'bg-neutral-100 dark:bg-neutral-800 text-accent-DEFAULT'
                    : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800',
                )
              }
            >
              <Sparkles className="w-4 h-4" aria-hidden="true" />
            </NavLink>

            <button
              type="button"
              onClick={toggle}
              aria-label={t('navigation.toggleColorScheme')}
              title={t('navigation.toggleColorScheme')}
              className={headerIconButtonClass}
            >
              {theme === 'light' ? (
                <Moon className="w-4 h-4" aria-hidden="true" />
              ) : (
                <Sun className="w-4 h-4" aria-hidden="true" />
              )}
            </button>

            <NavLink
              to="/settings"
              aria-label={t('navigation.settings')}
              title={t('navigation.settings')}
              className={({ isActive }) =>
                cn(
                  'hidden sm:inline-flex p-2 rounded-lg transition-colors',
                  focusRingClass,
                  isActive
                    ? 'bg-neutral-100 dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100'
                    : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800',
                )
              }
            >
              <Settings className="w-4 h-4" aria-hidden="true" />
            </NavLink>

            <UserMenu />
          </div>
        </div>
      </header>

      <EmailVerifiedBanner />

      <main className="flex-1 max-w-7xl mx-auto w-full px-4 py-6">
        <PageContent />
      </main>
    </div>
  )
}
