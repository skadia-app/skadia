const formats = new Map<string, Intl.NumberFormat>()

/** The number format of a locale; a plain number as options sets the exact number of decimals. */
export function cachedNumberFormat(options: Intl.NumberFormatOptions | number, locale: string): Intl.NumberFormat {
  const resolved =
    typeof options === 'number' ? { minimumFractionDigits: options, maximumFractionDigits: options } : options
  const key = `${locale}|${JSON.stringify(resolved)}`
  let format = formats.get(key)
  if (!format) {
    format = new Intl.NumberFormat(locale, resolved)
    formats.set(key, format)
  }
  return format
}
