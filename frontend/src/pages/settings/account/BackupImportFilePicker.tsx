import type { RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { webImportPartLimitBytes, type MultipartManifestPart } from './backupImport'
import { fmtKnownBytes } from '@/lib/format'

interface SingleZipPickerProps {
  inputRef: RefObject<HTMLInputElement | null>
  selectedFile: File | null
  singleFileError: string | null
  onSelect: (file: File | null) => void
}

export function SingleZipPicker({ inputRef, selectedFile, singleFileError, onSelect }: SingleZipPickerProps) {
  const { t } = useTranslation()
  return (
    <>
      <div className="flex items-center gap-3">
        <input
          ref={inputRef}
          type="file"
          accept=".zip,application/zip,application/x-zip-compressed"
          className="hidden"
          onChange={e => {
            const file = e.target.files?.[0] ?? null
            e.target.value = ''
            onSelect(file)
          }}
        />
        <button
          type="button"
          onClick={() => inputRef.current?.click()}
          className="px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('account.dataImport.selectFile')}
        </button>
        <span className="text-sm text-neutral-500 dark:text-neutral-400 truncate max-w-xs">
          {selectedFile ? selectedFile.name : t('account.dataImport.noFileSelected')}
        </span>
      </div>
      {singleFileError && <p className="text-xs text-red-600 dark:text-red-400">{singleFileError}</p>}
      <p className="text-xs text-neutral-400 dark:text-neutral-500">{t('account.dataImport.uploadHint')}</p>
    </>
  )
}

interface MultipartFilesPickerProps {
  inputRef: RefObject<HTMLInputElement | null>
  selectedCount: number
  hasManifest: boolean
  parts: readonly MultipartManifestPart[]
  fileByName: ReadonlyMap<string, File>
  error: string | null
  missingNames: readonly string[]
  hasOversizedParts: boolean
  onSelect: (files: FileList | null) => Promise<void>
}

export function MultipartFilesPicker({
  inputRef,
  selectedCount,
  hasManifest,
  parts,
  fileByName,
  error,
  missingNames,
  hasOversizedParts,
  onSelect,
}: MultipartFilesPickerProps) {
  const { t } = useTranslation()
  return (
    <div className="space-y-3">
      <div className="flex items-center gap-3">
        <input
          ref={inputRef}
          aria-label={t('account.dataImport.multipartFilesAria')}
          type="file"
          accept=".json,.zip,application/json,application/zip,application/x-zip-compressed"
          multiple
          className="hidden"
          onChange={e => {
            const files = e.target.files
            void onSelect(files)
            e.target.value = ''
          }}
        />
        <button
          type="button"
          onClick={() => inputRef.current?.click()}
          className="px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('account.dataImport.selectMultipartFiles')}
        </button>
        <span className="text-sm text-neutral-500 dark:text-neutral-400">
          {selectedCount > 0
            ? t('account.dataImport.fileCountSelected', { count: selectedCount })
            : t('account.dataImport.noFileSelected')}
        </span>
      </div>
      {error && <p className="text-xs text-red-600 dark:text-red-400">{error}</p>}
      {hasManifest && (
        <div className="rounded-lg border border-neutral-200 dark:border-neutral-700 divide-y divide-neutral-200 dark:divide-neutral-800">
          {parts.map(part => {
            const file = fileByName.get(part.name)
            const tooLarge = Boolean(file && file.size > webImportPartLimitBytes)
            return (
              <div key={part.name} className="flex items-center justify-between gap-3 px-3 py-2 text-xs">
                <div className="min-w-0">
                  <p className="truncate font-medium text-neutral-700 dark:text-neutral-300">{part.name}</p>
                  <p className={tooLarge ? 'text-red-600 dark:text-red-400' : 'text-neutral-500 dark:text-neutral-500'}>
                    {file ? fmtKnownBytes(file.size) : t('account.dataImport.missing')}
                    {tooLarge ? t('account.dataImport.webUploadLimitExceededSuffix') : ''}
                  </p>
                </div>
                <span
                  className={
                    file && !tooLarge ? 'text-green-600 dark:text-green-400' : 'text-neutral-400 dark:text-neutral-500'
                  }
                >
                  {file && !tooLarge ? t('account.dataImport.ready') : t('account.dataImport.open')}
                </span>
              </div>
            )
          })}
        </div>
      )}
      {missingNames.length > 0 && (
        <p className="text-xs text-red-600 dark:text-red-400">
          {t('account.dataImport.missingParts', { parts: missingNames.join(', ') })}
        </p>
      )}
      {hasOversizedParts && (
        <p className="text-xs text-red-600 dark:text-red-400">{t('account.dataImport.oversizedPartsHint')}</p>
      )}
    </div>
  )
}
