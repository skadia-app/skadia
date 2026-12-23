import type { ReactNode } from 'react'

/** Colours of the drawings: ink and paper follow the theme, the coloured parts follow the accent. */
const artColors =
  'text-accent-DEFAULT [--ink:var(--color-neutral-900)] [--paper:#fff] dark:[--ink:var(--color-neutral-200)] dark:[--paper:var(--color-neutral-900)]'

const spokes = Array.from({ length: 14 }, (_, index) => (index * 180) / 14)

function BikeWheel({ x, tire }: { x: number; tire: 'knobby' | 'medium' | 'slim' }) {
  return (
    <g transform={`translate(${x} 92)`} stroke="var(--ink)">
      {spokes.map(angle => (
        <path
          key={angle}
          d="M-5 0L10 51M5 0L-10 -51"
          strokeWidth=".7"
          opacity=".38"
          transform={`rotate(${angle.toFixed(2)})`}
        />
      ))}
      <circle r="55" strokeWidth={{ knobby: 9, medium: 6, slim: 4 }[tire]} />
      <circle r="51" stroke="currentColor" opacity=".7" />
      <circle r="48" strokeWidth="2" />
      {tire === 'knobby' && <circle r="60" strokeWidth="2" strokeDasharray="3 4" />}
      <circle r="11" strokeWidth="3" strokeDasharray="2 2" opacity=".6" />
      <circle r="4" fill="var(--paper)" strokeWidth="3" />
      <path d="M-34 -43a55 55 0 0 1 11-7" stroke="var(--paper)" strokeWidth="2" opacity=".88" />
    </g>
  )
}

function BikeArt({ type, suspension }: { type: string; suspension: boolean }) {
  const drop = /^bike\.(road|gravel)/.test(type)
  const tire = /^bike\.(mtb|bmx)/.test(type) ? 'knobby' : type.startsWith('bike.road') ? 'slim' : 'medium'
  return (
    <>
      <ellipse cx="153" cy="151" rx="131" ry="3" fill="var(--ink)" opacity=".06" />
      <BikeWheel x={69} tire={tire} />
      <BikeWheel x={243} tire={tire} />
      <g stroke="var(--ink)">
        <path d="M70 84L139 91Q152 96 138 110L62 107Q56 90 70 84" strokeWidth="1.7" />
        <path d="M70 94L63 106L70 111" strokeWidth="4" />
        <path d="M117 53L107 19M89 18Q101 20 123 18L104 15H89Z" strokeWidth="5" />
        <path d="M208 32L202 13L218 8H231" strokeWidth="4" />
        {drop && <path d="M214 12q27 8 9 23h-9" strokeWidth="4" />}
        <path d="M243 92L212 42" strokeWidth="6" />
        <path d="M216 48L225 62" stroke="#969da4" strokeWidth="5" />
        <path d="M243 92L224 61" strokeWidth="8" />
        <path d="M231 74l4 6" stroke="currentColor" strokeWidth="3" />
        <path d="M69 92L134 100L116 50Z" stroke="currentColor" strokeWidth="6" />
        <path d="M134 100L214 42" stroke="currentColor" strokeWidth="10" />
        <path d="M214 42l-6-13L116 50" stroke="currentColor" strokeWidth="7" />
        <path d="M163 76l24-17" stroke="white" opacity=".8" strokeWidth="2" />
        {suspension && (
          <>
            <path d="M120 59L163 47M122 59L112 78L133 100" strokeWidth="4" />
            <path d="M134 55l20-6" strokeWidth="9" />
            <path d="M134 55l20-6" stroke="#888" strokeDasharray="1 3" strokeWidth="8" />
            <circle cx="120" cy="59" r="3" fill="currentColor" />
          </>
        )}
        <circle cx="134" cy="100" r="11" strokeWidth="3" fill="var(--paper)" />
        <path d="M121 86L146 115h10" strokeWidth="4" />
        <path d="M210 15q19 7 11 19q-4 8-24 13" strokeWidth="1.2" />
      </g>
    </>
  )
}

const shoeArt = (
  <>
    <ellipse cx="153" cy="150" rx="131" ry="3" fill="var(--ink)" opacity=".06" />
    <g stroke="var(--ink)" strokeWidth="2.8">
      <path d="M36 58Q5 16 24 24L44 46" strokeWidth="5" />
      <path
        d="M28 103Q21 91 32 63L35 44Q37 33 47 37C65 44 66 64 92 56L112 47L114 27Q114 18 123 22L151 45L198 73Q221 82 245 84C270 87 279 94 283 108L265 122L185 130L79 112Z"
        fill="var(--paper)"
      />
      <path
        d="M28 103Q21 91 32 63L35 44Q37 33 47 37C65 44 66 64 92 56L112 47L114 27Q114 18 123 22L151 45L198 73Q221 82 245 84C270 87 279 94 283 108L265 122L185 130L79 112Z"
        fill="currentColor"
        fillOpacity=".27"
      />
      <path d="M37 44Q42 36 49 43Q72 74 94 60L117 49L121 60C86 77 79 80 54 59Z" fill="var(--ink)" />
      <path d="M31 66L61 80L99 112L34 105Q20 98 31 66Z" fill="var(--ink)" />
      <path d="M33 76L57 86L81 104L34 96Z" fill="currentColor" stroke="none" />
      <path d="M36 82l15 6" stroke="white" opacity=".8" />
      <path
        d="M83 106L124 55L140 62L107 109L135 113L154 69L168 76L155 117L174 118L185 81L198 86L193 124Z"
        fill="currentColor"
        strokeWidth="1.5"
      />
      <path d="M116 30L148 52L193 77L211 84L201 94L119 62Q107 55 116 30Z" fill="currentColor" strokeWidth="2" />
      <path d="M114 43Q93 27 101 21Q107 18 119 42Q143 8 147 24Q149 32 119 43L97 82M118 43L79 46" strokeWidth="3.5" />
      <g transform="translate(126 55)">
        <circle r="3.7" fill="var(--ink)" stroke="none" />
        <path d="M0 0L11 -11" strokeWidth="6" />
        <path d="M0 0L11 -11" stroke="white" strokeWidth="2.6" />
      </g>
      <g transform="translate(142 62.7)">
        <circle r="3.7" fill="var(--ink)" stroke="none" />
        <path d="M0 0L11 -11" strokeWidth="6" />
        <path d="M0 0L11 -11" stroke="white" strokeWidth="2.6" />
      </g>
      <g transform="translate(158 70.4)">
        <circle r="3.7" fill="var(--ink)" stroke="none" />
        <path d="M0 0L11 -11" strokeWidth="6" />
        <path d="M0 0L11 -11" stroke="white" strokeWidth="2.6" />
      </g>
      <g transform="translate(174 78.1)">
        <circle r="3.7" fill="var(--ink)" stroke="none" />
        <path d="M0 0L11 -11" strokeWidth="6" />
        <path d="M0 0L11 -11" stroke="white" strokeWidth="2.6" />
      </g>
      <g transform="translate(190 85.8)">
        <circle r="3.7" fill="var(--ink)" stroke="none" />
        <path d="M0 0L11 -11" strokeWidth="6" />
        <path d="M0 0L11 -11" stroke="white" strokeWidth="2.6" />
      </g>
      <path d="M211 116Q239 109 249 85Q275 88 283 108L267 119Z" fill="var(--ink)" />
      <path d="M238 107L254 91L269 98" stroke="currentColor" strokeWidth="3" />
      <path
        d="M23 108Q17 120 31 131L34 137H47L50 133L57 134L60 140L75 141L78 136H85L89 141H102L111 135Q129 131 149 140L154 146H166L169 142H176L180 147H194L196 142L203 141L208 146L221 145L224 139L232 138L237 142L249 139L250 133L257 131L263 133L275 127L274 122Q288 116 287 103L266 111Z"
        fill="var(--ink)"
      />
      <path
        d="M25 94C69 102 98 99 138 107Q221 127 284 100Q291 104 281 113C247 138 183 138 146 130Q120 124 102 130L41 126Q25 124 22 107Z"
        fill="var(--paper)"
      />
      <path d="M27 100Q90 106 124 110L103 122L31 113Z" fill="currentColor" stroke="none" />
      <path d="M39 108l53 5M154 115Q212 129 259 114" strokeWidth="1.3" opacity=".62" />
      <path d="M155 131l7-7m16 10l6-8m18 8l5-8m19 5l4-7m17 3l2-7" strokeWidth="2" />
    </g>
  </>
)

const ski = (
  <>
    <ellipse cx="-5" cy="14" rx="134" ry="5" fill="var(--ink)" opacity=".075" />
    <g stroke="var(--ink)" strokeWidth="2" fill="var(--paper)">
      <path
        d="M-143 -8Q-28 -4 88 -10L128 -11Q143 -12 145 -5L145 1Q141 12 116 13Q-18 9 -139 13L-143 9Z"
        fill="var(--ink)"
      />
      <path d="M-143 -9Q-25 -4 88 -11Q142 -17 145 -5Q143 7 117 9Q-18 5 -143 9Z" fill="currentColor" />
      <path d="M-140 -6L-56 -4M52 -6L123 -10" stroke="white" opacity=".75" strokeWidth="1.2" />
      <path d="M-128 -8L-112 8H-97L-113 -7ZM69 6L105 -11L121 -12L86 7Z" stroke="none" fill="var(--paper)" />
      <path d="M-107 -7L-92 7M-100 -7L-85 7M93 7L129 -11" strokeWidth="2.5" />
      <path d="M-133 -5V5M127 4Q138 1 139 -4" fill="none" />
      <path d="M-54 -3H31L35 4H-49Z" fill="var(--ink)" />
      <path d="M-32 1H8" stroke="var(--paper)" strokeDasharray="3 3" strokeWidth="1.3" />
      <path d="M-53 2L-58 -10L-50 -17L-34 -15L-32 -9L-38 -2L-36 3H-48Z" />
      <path d="M-54 -10L-41 -9L-37 -14M-41 -9L-44 1M-34 -11L-26 -12" fill="none" strokeWidth="3" />
      <path d="M-50 -15L-56 -23H-62" fill="none" strokeWidth="3" />
      <path d="M-39 3L-55 14H-66" strokeWidth="2.5" fill="none" />
      <path d="M12 3L10 -10L16 -16L27 -11L34 -19L38 -16L33 -5L39 0L34 4H21Z" />
      <path d="M13 -9L23 -4L34 -6M23 -4V3" strokeWidth="3" fill="none" />
      <circle cx="17" cy="-5" r="2.5" fill="currentColor" strokeWidth="1" />
    </g>
  </>
)

const skiArt = (
  <g transform="translate(155 80) rotate(-19)">
    <g transform="translate(0 -18)">{ski}</g>
    <g transform="translate(0 18)">{ski}</g>
  </g>
)

// Built unlike the drawn bicycle, so its picture would be wrong.
const otherBuild = /^bike\.(cargo|tandem|recumbent|unicycle|tricycle|balance)/

function drawing(type: string, scope: string, suspension: boolean): ReactNode {
  if (scope === 'bike' && !otherBuild.test(type)) return <BikeArt type={type} suspension={suspension} />
  if (scope === 'shoes') return shoeArt
  if (type === 'ski' || type.startsWith('ski.')) return skiArt
  return undefined
}

/** A drawing of the kind of equipment; nothing for kinds without a fitting one. */
export function gearArt({ type, scope, suspension = false }: { type: string; scope: string; suspension?: boolean }) {
  const art = drawing(type, scope, suspension)
  return (
    art && (
      <svg
        viewBox="0 0 310 160"
        fill="none"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
        focusable="false"
        className={`size-full ${artColors}`}
      >
        {art}
      </svg>
    )
  )
}
