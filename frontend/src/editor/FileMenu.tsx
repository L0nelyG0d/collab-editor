import { useEffect, useId, useRef, useState } from 'react'
import './FileMenu.css'

interface Props {
  /** Downloads need the editor's content (not there while a version is previewed). */
  canDownload: boolean
  copying: boolean
  onCopy: () => void
  onDownload: (format: 'md' | 'html') => void
  onPrint: () => void
}

/**
 * The document's file actions behind one header button: a disclosure (not an
 * ARIA menu), so Tab moves through the actions and Escape closes it.
 */
export function FileMenu({ canDownload, copying, onCopy, onDownload, onPrint }: Props) {
  const id = useId()
  const [open, setOpen] = useState(false)
  const buttonRef = useRef<HTMLButtonElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const wrapRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    panelRef.current?.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus()
    // A click elsewhere closes it, leaving focus where that click put it.
    const onPointerDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [open])

  function close() {
    setOpen(false)
    buttonRef.current?.focus()
  }

  const act = (action: () => void) => () => {
    close()
    action()
  }

  return (
    <div
      className="file-menu"
      ref={wrapRef}
      onKeyDown={(e) => {
        if (e.key === 'Escape' && open) {
          e.stopPropagation()
          close()
        }
      }}
    >
      <button
        ref={buttonRef}
        type="button"
        className="button editor-share"
        aria-expanded={open}
        aria-controls={`${id}-panel`}
        onClick={() => setOpen((o) => !o)}
      >
        File
      </button>
      {open && (
        <div ref={panelRef} id={`${id}-panel`} className="file-menu__panel" role="group" aria-label="File">
          <button type="button" className="file-menu__item" onClick={act(onCopy)} disabled={copying}>
            {copying ? 'Copying…' : 'Make a copy'}
          </button>
          <button type="button" className="file-menu__item" onClick={act(() => onDownload('md'))} disabled={!canDownload}>
            Download as Markdown (.md)
          </button>
          <button type="button" className="file-menu__item" onClick={act(() => onDownload('html'))} disabled={!canDownload}>
            Download as HTML (.html)
          </button>
          <button type="button" className="file-menu__item" onClick={act(onPrint)}>
            Print
          </button>
        </div>
      )}
    </div>
  )
}
