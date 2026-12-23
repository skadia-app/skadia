import type { ReactNode } from 'react'

export const partIcons = {
  frame: <path d="M3 19 8 6l12 1 1 3-10 9H3l6-9 10 1M8 6 6.5 3.5M19 4l2.5 7.5" />,
  fork: (
    <path d="M10 3h4v5h-4zM5 10c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2v3h-4v-2H9v2H5zM5 13h4v6l-2 2-2-2zM15 13h4v6l-2 2-2-2z" />
  ),
  shock: (
    <>
      <circle cx="12" cy="4" r="2" />
      <circle cx="12" cy="20" r="2" />
      <path d="M8.5 7h7v10h-7zM8.5 10l7-1M8.5 13l7-1M8.5 16l7-1" />
    </>
  ),
  cassette: (
    <>
      <path d="M7 5c1.5-2 3.8-3 6-3 4.9 0 9 4.1 9 9 0 2.8-1.2 5.3-3.2 7M8 5a8.6 8.6 0 0 1 3-.8l.5 1.8 2.6.7 1.5-1.1a8.6 8.6 0 0 1 2.3 2.3l-1.1 1.5.7 2.6 1.8.5a8.6 8.6 0 0 1-.8 3l-1.9-.3-1.9 1.9.3 1.9a8.6 8.6 0 0 1-3 .8l-.5-1.8-2.6-.7-1.5 1.1a8.6 8.6 0 0 1-2.3-2.3l1.1-1.5-.7-2.6-1.8-.5a8.6 8.6 0 0 1 .8-3l1.9.3 1.9-1.9z" />
      <circle cx="11.5" cy="12" r="2.4" />
    </>
  ),
  chain: (
    <g transform="rotate(-36 12 12)">
      <rect x="2.5" y="8.5" width="19" height="7" rx="3.5" />
      <circle cx="6" cy="12" r="1" fill="currentColor" stroke="none" />
      <circle cx="18" cy="12" r="1" fill="currentColor" stroke="none" />
      <path d="M9.5 12h5M8 6h8m-8 12h8" />
    </g>
  ),
  belt: (
    <>
      <rect x="2.5" y="5.5" width="19" height="13" rx="6.5" />
      <path d="M9 9.5h6a2.5 2.5 0 0 1 0 5H9a2.5 2.5 0 0 1 0-5ZM10 7.5v2m4-2v2m-4 5v2m4-2v2" />
    </>
  ),
  pedals: (
    <g transform="rotate(-22 12 12)">
      <rect x="4" y="6" width="14" height="12" rx="1.5" />
      <path d="M2 12h18l2-2M8 6v12m6-12v12" />
    </g>
  ),
  power_meter: (
    <>
      <circle cx="8" cy="8" r="4.5" />
      <path d="m11.4 11 5 6.6a2.2 2.2 0 1 0 3.2-2.8L12.5 8M8.7 5.5 7 8.3h2.2L7.5 11M15.5 4a6 6 0 0 1 3.7 3.7M16.5 1.5a8.6 8.6 0 0 1 5.2 5.2" />
    </>
  ),
  rim: (
    <>
      <circle cx="12" cy="12" r="9" />
      <circle cx="12" cy="12" r="6.2" strokeDasharray="1 3" />
    </>
  ),
  wheel: (
    <>
      <circle cx="12" cy="12" r="9.25" />
      <circle cx="12" cy="12" r="2.5" />
      <path d="M12 2.75v6.75m0 5v6.75M4 7.4l5.8 3.35m4.4 2.5L20 16.6m0-9.2-5.8 3.35m-4.4 2.5L4 16.6" />
    </>
  ),
  hub: (
    <>
      <path d="M3 12h3m12 0h3M8 9h8m-8 6h8" />
      <ellipse cx="7" cy="12" rx="1.8" ry="5.5" />
      <ellipse cx="17" cy="12" rx="1.8" ry="5.5" />
    </>
  ),
  spoke: <path d="m3.5 14.5-1.5-1.5L13 2m-7 16-1.5-1.5L17 4m-7.5 17-1.5-1.5L21 6m-4 1 2 2M13 5l2 2" />,
  rim_tape: (
    <>
      <circle cx="10.5" cy="9.5" r="6.5" />
      <circle cx="10.5" cy="9.5" r="2.7" />
      <path d="M4.6 12.3 6 17c.7 2.3 2.9 3.5 5.5 3.5h9v-4h-9" />
    </>
  ),
  tire: (
    <>
      <ellipse cx="9.5" cy="12" rx="6.5" ry="9" />
      <ellipse cx="9.5" cy="12" rx="3.3" ry="5.6" />
      <path d="M9.5 3H14c3.9 0 7 4 7 9s-3.1 9-7 9H9.5M14.4 6.1l3.9-1.6m-2.5 5.3 4.6-1.9M16 14l4.8-2.2m-5.7 6.1 5-2.3" />
    </>
  ),
  tube: (
    <>
      <circle cx="12" cy="12" r="8.75" />
      <circle cx="12" cy="12" r="6" />
      <path d="m16.2 7.8-3.9 3.9m-1-1 2 2" />
    </>
  ),
  brake: (
    <path d="M5 7a10 10 0 0 1 13 0l2 3-3 2-2-2a6 6 0 0 0-6 0l-2 2H4l1-5zm13 4c-.5 4-4.5 8-11 9H4v-2l3-.5c4-.7 6.5-2.6 8-5.5" />
  ),
  brake_pads: (
    <>
      <path d="M4 9h3V6h3v3h3v7a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2zM14 5h2V3h3v2h2v8a2 2 0 0 1-2 2h-3M4 13h9" />
    </>
  ),
  brake_rotor: (
    <>
      <path d="M9 3.7a9 9 0 0 1 6 0l.6 1.5 1.6.2a9 9 0 0 1 3.7 5.1l-1 1.5 1 1.5a9 9 0 0 1-3.7 5.1l-1.6.2-.6 1.5a9 9 0 0 1-6 0l-.6-1.5-1.6-.2A9 9 0 0 1 3.1 13.5l1-1.5-1-1.5a9 9 0 0 1 3.7-5.1l1.6-.2z" />
      <circle cx="12" cy="12" r="1.8" />
      <path d="M8.8 7.5a5.5 5.5 0 0 1 6.4 0M6.5 11.5a5.5 5.5 0 0 0 3.2 5.5m7.8-5.5a5.5 5.5 0 0 1-3.2 5.5" />
    </>
  ),
  handlebar: <path d="M2.5 9h5L10 11h4l2.5-2h5v5a3 3 0 0 1-3 3h-1v-3h1v-2M2.5 9v5a3 3 0 0 0 3 3h1v-3h-1v-2" />,
  saddle: (
    <>
      <path d="M3.3 7.5c2-1.8 4.5-1.1 6.8.1L13 9h6.2c1.2 0 2.1.8 2.1 1.8 0 1.1-.9 2-2.1 2.1L8 14c-3.7.4-6.7-1.2-5.8-4.4.2-.9.5-1.6 1.1-2.1zM6 14l3.3 4h4.8l3.4-4.8" />
    </>
  ),
  tubeless_sealant: (
    <path d="M12 2.5c2.5 4.6 6.5 8.1 6.5 12A6.5 6.5 0 0 1 12 21a6.5 6.5 0 0 1-6.5-6.5c0-3.9 4-7.4 6.5-12zM9 14.5a3 3 0 0 0 3 3" />
  ),
  insole: (
    <path d="M6.8 8.8C7.2 4.6 9.2 2.5 13 2.5c4.3 0 6 2.5 4.8 5.8-1 2.8-3.6 4.3-4.8 6.9-.8 1.9-.5 3.7-2 5.1-1.6 1.4-4.7.6-5.2-1.6-.6-2.6.4-5.3 1-9.9zM8.6 16.7c.8.3 1.7.6 3.5.6" />
  ),
  laces: (
    <path d="M12 10.5C9.5 4.8 3 3.4 3 7.5c0 3.1 5.1 3.7 9 3Zm0 0c2.5-5.7 9-7.1 9-3 0 3.1-5.1 3.7-9 3zm0 0c-.5 5-4 4.3-5.5 8.5M12 10.5c1 4.4 5 4.2 5.5 8.5" />
  ),
  binding: <path d="M2 18h20M4 18v-5l2-4h4v4H7.5v5m8.5 0v-4h-2v-3h3.5l1-4H21v6.5L19 18" />,
  skin: (
    <g transform="rotate(42 12 12)">
      <path d="M9 5a3 3 0 0 1 6 0l-.7 14.5h-4.6L9 5zm1.2 14.5V22h3.6v-2.5M9 7l5.8-2M9.3 11l5.3-2m-5.1 6 4.9-2" />
    </g>
  ),
  seat: <path d="m5 3 3 1.5 2 10.5h8l2 4.5H8c-2.3 0-3.2-1.3-3.5-3.3L2.5 5zM6.5 10l2.2-1" />,
  strap: (
    <>
      <rect x="8" y="7.5" width="8" height="9" rx="1.5" />
      <path d="M8 9.5H2.5v5H8m8-5h5.5v5H16m-4-7v9" />
    </>
  ),
  bag: <path d="M8 7a4 4 0 0 1 8 0M8 7h8l4 4v7.5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V11l4-4zm-4 5h16M8 12v3" />,
  liner: <path d="m8 4-5 2 1 6 3-.6V21h10v-9.6l3 .6 1-6-5-2a4 4 0 0 1-8 0zm2 7v7m4-7v7" />,
  case: (
    <>
      <rect x="5.5" y="3" width="13" height="18" rx="3" />
      <path d="M5.5 9h13M10 6h4m-5 3v3" />
    </>
  ),
  insert: <path d="m3 13 9 4 9-4v5l-9 4-9-4zm3-3 6 2.8 6-2.8V5l-6-2.8L6 5zm0-5 6 2.8L18 5m-6 2.8v5" />,
  accessory: <path d="m11 3 9 0v9l-8 8a1.5 1.5 0 0 1-2.1 0l-6-6a1.5 1.5 0 0 1 0-2.1zm5 4h.01" />,
} satisfies Record<string, ReactNode>

export type PartIconKey = keyof typeof partIcons

export const neutralPartIcon = <path d="m12 3 8 4.5v9L12 21l-8-4.5v-9zm-8 4.5 8 4.5 8-4.5M12 12v9" />

export function isPartIconKey(icon: string | null | undefined): icon is PartIconKey {
  return typeof icon === 'string' && Object.hasOwn(partIcons, icon)
}
