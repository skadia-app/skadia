export interface NoticeText {
  text: string
  /** The language of the text, null when it is the one of the user. */
  foreign: string | null
}

/** The text in the language of the user, else in English, German or any other. Null when there is none. */
export function noticeText(texts: Record<string, string>, language: string): NoticeText | null {
  const own = language.split('-')[0]
  const hasText = (key: string) => texts[key]?.trim()
  const found = [own, 'en', 'de'].find(hasText) ?? Object.keys(texts).sort().find(hasText)
  return found === undefined ? null : { text: texts[found], foreign: found === own ? null : found }
}

/** The name of a language in the language of the user. */
export function languageName(code: string, language: string): string {
  try {
    return new Intl.DisplayNames([language], { type: 'language' }).of(code) ?? code
  } catch {
    return code
  }
}
