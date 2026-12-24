import type { TFunction } from 'i18next'

/** The largest document the server takes (maxDocumentBytes); the texts about it name the size. */
export const MAX_DOCUMENT_BYTES = 30 * 1024 * 1024

class DocumentTooLargeError extends Error {}

/** The file to upload; one the server would refuse for its size is not sent. */
export function checkedDocument(file: File): File {
  if (file.size > MAX_DOCUMENT_BYTES) throw new DocumentTooLargeError()
  return file
}

/** What to say about a failed upload: that the file is too large, or else the given text. */
export function uploadFailure(error: unknown, t: TFunction, otherwise: string): string {
  return error instanceof DocumentTooLargeError ? t('gearPages.documents.fileTooLarge') : otherwise
}
