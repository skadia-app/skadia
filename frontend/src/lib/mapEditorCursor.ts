import './mapEditorCursor.css'

/** Change only the editor's visual cursor; pointer and drawing state stay local. */
export function setMapEditorCursor(el: HTMLElement, scope: 'pze' | 'ze', cursor: 'crosshair' | 'grabbing' | '') {
  el.classList.remove(`${scope}-cursor-crosshair`, `${scope}-cursor-grabbing`)
  if (cursor) el.classList.add(`${scope}-cursor-${cursor}`)
}
