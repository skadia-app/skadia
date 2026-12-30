import type { SVGProps } from 'react'

function OutlineIcon(props: SVGProps<SVGSVGElement>) {
  return (
    <svg
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      {...props}
    />
  )
}

export function UploadIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className}>
      <path d="M4 16v1a2 2 0 002 2h12a2 2 0 002-2v-1M12 12V4m0 0l-3.5 3.5M12 4l3.5 3.5" />
    </OutlineIcon>
  )
}

export function FileIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className}>
      <path d="M14 2H6a2 2 0 00-2 2v16a2 2 0 002 2h12a2 2 0 002-2V8z" />
      <polyline points="14 2 14 8 20 8" />
    </OutlineIcon>
  )
}

export function FolderIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className}>
      <path d="M22 19a2 2 0 01-2 2H4a2 2 0 01-2-2V5a2 2 0 012-2h5l2 3h9a2 2 0 012 2z" />
    </OutlineIcon>
  )
}

export function ChevronRightIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className}>
      <polyline points="9 18 15 12 9 6" />
    </OutlineIcon>
  )
}

export function PencilIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className}>
      <path d="M11 4H4a2 2 0 00-2 2v14a2 2 0 002 2h14a2 2 0 002-2v-7" />
      <path d="M18.5 2.5a2.121 2.121 0 013 3L12 15l-4 1 1-4 9.5-9.5z" />
    </OutlineIcon>
  )
}

export function SpinnerIcon({ className }: { className?: string }) {
  return (
    <svg className={className} fill="none" viewBox="0 0 24 24">
      <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
      <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v8H4z" />
    </svg>
  )
}

export function CheckIcon({ className }: { className?: string }) {
  return (
    <OutlineIcon className={className} strokeWidth="2.5">
      <path d="M5 13l4 4L19 7" />
    </OutlineIcon>
  )
}
