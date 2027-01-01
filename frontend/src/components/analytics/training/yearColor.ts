const YEAR_COLORS = ['#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6', '#ec4899', '#06b6d4', '#84cc16']

export type YearLineType = 'solid' | 'dashed' | 'dotted'

/**
 * The color of a year in all charts that compare years. It follows from the year
 * alone, so it does not change with the years that are shown or selected.
 */
export function yearColor(year: number): string {
  return YEAR_COLORS[year % YEAR_COLORS.length]
}

/**
 * The colors repeat, so the years before the latest round of them are drawn with
 * another line. It counts back from the current year, not from the years shown.
 */
export function yearLineType(year: number, currentYear: number): YearLineType {
  const round = Math.floor((currentYear - year) / YEAR_COLORS.length)
  if (round <= 0) return 'solid'
  return round === 1 ? 'dashed' : 'dotted'
}

/** How a chart draws the line of a year. */
export function yearLineStyle(year: number, currentYear: number) {
  const color = yearColor(year)
  return { lineStyle: { width: 2, color, type: yearLineType(year, currentYear) }, itemStyle: { color } }
}

/** How a chart draws the bars of a year. An outline stands for the line. */
export function yearBarStyle(year: number, currentYear: number) {
  const color = yearColor(year)
  const type = yearLineType(year, currentYear)
  if (type === 'solid') return { itemStyle: { color } }
  return { itemStyle: { color: `${color}66`, borderColor: color, borderWidth: 1, borderType: type } }
}
