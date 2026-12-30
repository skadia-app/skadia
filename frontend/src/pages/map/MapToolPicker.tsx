import { useState, type ReactNode, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, ChevronDown } from 'lucide-react'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

interface MapTool {
  key: string
  label: string
  title?: string
  icon?: ReactNode
  active?: boolean
  unavailable?: boolean
  disabled?: boolean
  trigger?: RefObject<HTMLButtonElement | null>
  run: () => void
}

interface Props {
  tools: MapTool[]
  collapsed: boolean
  hidden: boolean
  inHeader: boolean
  containerRef: RefObject<HTMLDivElement | null>
  rowRef: RefObject<HTMLDivElement | null>
}

const button =
  'flex items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border px-3 py-1.5 text-xs font-medium shadow-md backdrop-blur-sm transition-colors cursor-pointer focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'
const neutral =
  'border-neutral-300 bg-white/95 text-neutral-700 hover:bg-neutral-100 dark:border-neutral-600 dark:bg-neutral-800/95 dark:text-neutral-300 dark:hover:bg-neutral-700'

function ToolMenu({ tools }: Pick<Props, 'tools'>) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <DropdownMenu modal={false} open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          ref={node => {
            // A menu item disappears on selection. Return to the visible trigger,
            // including after resizing or restoring a hidden map.
            for (const tool of tools) if (tool.trigger) tool.trigger.current = node
          }}
          className={`${button} ${neutral}`}
        >
          {t('map.tools')}
          <ChevronDown aria-hidden size={14} className={open ? 'rotate-180' : ''} />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        collisionPadding={8}
        className="max-h-[var(--radix-dropdown-menu-content-available-height)] overflow-y-auto"
      >
        {tools.map(tool => (
          <DropdownMenuItem
            key={tool.key}
            disabled={tool.disabled}
            title={tool.title}
            onSelect={tool.run}
            className={`min-h-10 gap-2 text-sm ${tool.disabled || tool.unavailable ? 'opacity-50' : ''}`}
          >
            <span className="flex w-4 justify-center">{tool.icon}</span>
            {tool.label}
            {tool.active && <Check size={16} aria-hidden className="ml-auto text-accent-DEFAULT" />}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** Keep the full row measurable like the base map picker, with only the visible actions focusable. */
export function MapToolPicker({ tools, collapsed, hidden, inHeader, containerRef, rowRef }: Props) {
  return (
    <div
      ref={containerRef}
      hidden={hidden}
      className={inHeader ? 'fixed right-2 top-[3.875rem] z-30' : 'absolute top-3 right-4 z-20'}
    >
      <div
        ref={rowRef}
        inert={collapsed}
        aria-hidden={collapsed || undefined}
        className={`flex w-max gap-1.5 ${collapsed ? 'invisible pointer-events-none absolute right-0' : ''}`}
      >
        {tools.map(tool => (
          <button
            key={tool.key}
            type="button"
            ref={collapsed ? undefined : tool.trigger}
            disabled={tool.disabled}
            title={tool.title}
            aria-pressed={tool.active}
            onClick={tool.run}
            className={`${button} ${tool.active ? 'bg-accent-DEFAULT border-accent-DEFAULT text-white' : neutral} ${tool.disabled || tool.unavailable ? 'opacity-50 cursor-not-allowed' : ''}`}
          >
            {tool.icon}
            {tool.label}
          </button>
        ))}
      </div>
      {collapsed && !hidden && <ToolMenu tools={tools} />}
    </div>
  )
}
