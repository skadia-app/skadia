import type { ReactNode } from 'react'
import type { PartIconKey } from './partIcons'

const accent = 'var(--color-accent-DEFAULT)'
const paper = 'var(--paper)'
const shade = 'color-mix(in srgb, currentColor 13%, var(--paper))'

function around(count: number, shape: ReactNode) {
  return Array.from({ length: count }, (_, index) => (
    <g key={index} transform={`rotate(${(360 * index) / count} 18 18)`}>
      {shape}
    </g>
  ))
}

/** Two-tone drawings on a 36 px grid for lists; types without one use their line icon. */
export const partArt: Partial<Record<PartIconKey, ReactNode>> = {
  wheel: (
    <>
      <circle cx="18" cy="18" r="14" strokeWidth="2.4" />
      {around(10, <path d="M17 16L18 4.5" strokeWidth="1.15" />)}
      <circle cx="18" cy="18" r="3" fill={accent} />
    </>
  ),
  tire: (
    <g transform="rotate(32 18 18)">
      <ellipse cx="15.5" cy="18" rx="9.5" ry="15" fill={shade} />
      <ellipse cx="20" cy="18" rx="9.5" ry="15" fill={paper} />
      <ellipse cx="20" cy="18" rx="6" ry="11" fill={paper} />
      <path d="M10 6h4m-6 4h4m-5.3 5h4M6.5 20h4.2m-3.5 5h4.4m-2.6 4h4" strokeWidth="2.4" />
      <path d="M25 29Q32 17 26 8" stroke={accent} strokeWidth="2.1" />
    </g>
  ),
  spoke: (
    <g transform="rotate(32 18 18)">
      {[-7, 0, 7].map(x => (
        <g key={x} transform={`translate(${x} 0)`}>
          <path d="M16 4h2v23" strokeWidth="1.8" />
          <rect x="16.35" y="25" width="3.3" height="6" rx=".7" fill={x ? shade : accent} strokeWidth="1.4" />
          <path d="M15.5 31h5" />
        </g>
      ))}
    </g>
  ),
  rim_tape: (
    <>
      <path d="M5 10c6-9 24-7 25 3v9c0 11-27 11-27 0V13Z" fill={shade} />
      <ellipse cx="16.5" cy="13" rx="13.5" ry="8" fill={paper} />
      <ellipse cx="16.5" cy="13" rx="7" ry="4" fill={shade} />
      <path d="M16 21q10 0 16-3v9q-8 3-16 3z" fill={accent} />
    </>
  ),
  tubeless_sealant: (
    <>
      <path d="M10 10V7l3-5 3 5v3m-7 3v-3h8v3l3 4v12q0 3-3 3H9q-3 0-3-3V17Z" fill={shade} />
      <path d="M6 19h14v9H6z" fill={paper} />
      <path d="M28 11c0 2-4 6-4 9a4 4 0 1 0 8 0c0-3-3-6-4-9Z" fill={accent} />
      <path d="M10 23.5h6" stroke={accent} strokeWidth="2.5" />
    </>
  ),
  tube: (
    <g transform="rotate(-32 18 18)">
      <ellipse cx="18" cy="18" rx="15.5" ry="11" fill={shade} />
      <ellipse cx="18" cy="18" rx="11" ry="6.5" fill={paper} />
      <path d="M18 24v-6" strokeWidth="3.5" />
      <path d="M18 17v3" stroke={accent} strokeWidth="2" />
    </g>
  ),
  brake_rotor: (
    <>
      <circle cx="18" cy="18" r="14.8" fill={shade} />
      <circle cx="18" cy="18" r="10.6" fill={paper} />
      {around(12, <circle cx="18" cy="5.25" r=".95" stroke="none" fill="currentColor" />)}
      {around(6, <path d="M17 14 14 8.5" strokeWidth="2.6" />)}
      <circle cx="18" cy="18" r="4.3" fill={accent} />
      <circle cx="18" cy="18" r="1.8" fill={paper} stroke="none" />
    </>
  ),
  cassette: (
    <>
      <path d="M3 21v4Q18 36 33 25v-4" fill={shade} />
      <path
        d="m3 22 3-1-2-2 4-1-1-2 22 0-1 2 4 1-2 2 3 1-3 2-4-.4-1 2.4h-5l-2 1.8-3-1.8h-5l-1-2.4-3 .4z"
        fill={paper}
      />
      <ellipse cx="18" cy="17" rx="12.5" ry="5.3" fill={shade} />
      <ellipse cx="18" cy="13" rx="9.5" ry="4.7" fill={paper} />
      <ellipse cx="18" cy="9" rx="6.4" ry="3.7" fill={accent} />
      <ellipse cx="18" cy="9" rx="2.5" ry="1.5" stroke="none" fill="currentColor" />
    </>
  ),
  fork: (
    <>
      <path d="M18 2v7M9 10Q18 6 27 10M10 10v10m16-10v10" strokeWidth="3.4" />
      <path d="M10 19q8-11 16 0M10 29h16" strokeWidth="2.1" />
      {[10, 26].map(x => (
        <g key={x}>
          <rect x={x - 2.4} y="17" width="4.8" height="14" rx="1.5" fill={accent} />
          <path d={`M${x - 1.5} 7h3`} />
        </g>
      ))}
    </>
  ),
  shock: (
    <g transform="rotate(35 18 18)">
      <circle cx="18" cy="4.5" r="2.6" />
      <circle cx="18" cy="31.5" r="2.6" />
      <path d="M18 7v22" strokeWidth="3.8" />
      <rect x="14" y="9" width="8" height="15" rx="2" fill={shade} />
      <path d="M12 9h12M12 25h12" strokeWidth="2.7" />
      <path d="M12 13l12-2m-12 6 12-2m-12 6 12-2m-10 6 10-2" stroke={accent} strokeWidth="2.6" />
    </g>
  ),
  chain: (
    <g transform="rotate(45 18 18)">
      {[0, 14].map(y => (
        <path
          key={y}
          transform={`translate(0 ${y})`}
          d="M12 4a6 6 0 0 1 12 0c0 3-2 4-2 7s2 4 2 7a6 6 0 1 1-12 0c0-3 2-4 2-7s-2-4-2-7Z"
          fill={y ? shade : paper}
        />
      ))}
      {[4, 18, 32].map(y => (
        <circle key={y} cx="18" cy={y} r="2.5" fill={y === 18 ? accent : paper} />
      ))}
    </g>
  ),
  power_meter: (
    <>
      <path d="m15 17 9 12a3.4 3.4 0 1 0 5-4.4L18 13Z" fill={shade} />
      <circle cx="26.5" cy="27" r="1.4" fill="currentColor" stroke="none" />
      <circle cx="12" cy="12" r="8" fill={paper} />
      <path d="M13.2 6.5 9.5 12.6h5L10.8 17.5" stroke={accent} strokeWidth="2.6" />
      <path d="M24 5a10 10 0 0 1 6.5 6.5M26 1.5a14 14 0 0 1 8 8" strokeWidth="2.1" />
    </>
  ),
  brake_pads: [2, 20].map(x => (
    <g key={x} transform={`translate(${x} 0) rotate(${x > 2 ? 7 : -7} 7 18)`}>
      <path d="M1 28V13q0-2 2-2h1V6q3-5 6 0v5h1q2 0 2 2v15q-6 5-12 0Z" fill={shade} />
      <circle cx="7" cy="7.5" r="1.25" fill="currentColor" stroke="none" />
      <path d="M4 14h6v12q-3 2-6 0Z" fill={x > 2 ? accent : 'currentColor'} stroke="none" />
    </g>
  )),
  saddle: (
    <>
      <path d="M8 15q5 9 11 8h4l7-7m-14 7-2 7h4l2-7" strokeWidth="2.1" />
      <path d="M3 9Q4 6 11 9c6 4 13 1 20 4q4 2 1 4H14Q3 16 3 9Z" fill={shade} />
      <path d="M5 11Q10 15 16 14" stroke={accent} strokeWidth="2.5" />
    </>
  ),
  belt: (
    <g transform="rotate(-32 18 18)">
      <rect x="2" y="10" width="32" height="16" rx="8" fill={shade} />
      <rect x="6" y="14" width="24" height="8" rx="4" strokeDasharray="2 2" />
    </g>
  ),
  insole: (
    <g transform="rotate(22 18 18)">
      <path
        d="M9 32C2 31 9 22 5 15 0 3 12 0 15 6c3 7-1 9-1 17 0 3 1 10-5 9ZM27 32c7-1 0-10 4-17C36 3 24 0 21 6c-3 7 1 9 1 17 0 3-1 10 5 9Z"
        fill={shade}
      />
      <path d="M8 10h5m10 0h5" stroke={accent} strokeWidth="3" />
    </g>
  ),
  laces: (
    <>
      <path d="m8 6 20 10L8 26l15 5M27 5 8 16l20 10M7 3v6m20 14v6" strokeWidth="2.5" />
      <path d="m26 6 4-3m-8 27 5 2" stroke={accent} strokeWidth="3" />
    </>
  ),
  binding: (
    <>
      <path d="M3 27h30M6 24V10l8 3 2 5-6 2v4zm16 0v-4l-3-2v-3l11-2v11Z" fill={shade} />
      <path d="m25 14 5-7m-2 1h4" strokeWidth="2.8" />
      <path d="M9 15v4m15-1h4" stroke={accent} strokeWidth="2.5" />
    </>
  ),
  skin: (
    <g transform="rotate(35 18 18)">
      {[9, 20].map(x => (
        <g key={x}>
          <rect x={x} y="4" width="7" height="28" rx="3" fill={shade} />
          <path stroke={accent} d={`M${x + 2} 10h3m-3 5h3m-3 5h3m-3 5h3`} />
        </g>
      ))}
    </g>
  ),
}
