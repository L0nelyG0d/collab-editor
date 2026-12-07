import { useEditorState, type Editor } from '@tiptap/react'
import { useId, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react'
import { Dialog } from '../components/Dialog'
import { countText, type StyleAttr } from './extensions'
import {
  DEFAULT_FONT,
  DEFAULT_FONT_SIZE,
  FONT_FAMILIES,
  FONT_SIZES,
  HIGHLIGHTS,
  TEXT_COLORS,
  validateLinkInput,
  type Alignment,
} from './formatting'
import './Toolbar.css'

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
const MOD = isMac ? '⌘' : 'Ctrl'
const SHIFT = isMac ? '⇧' : 'Shift'
const ALT = isMac ? '⌥' : 'Alt'

function Icon({ d }: { d: string }) {
  return (
    <svg viewBox="0 0 20 20" width="18" height="18" aria-hidden="true" focusable="false">
      <path d={d} fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

const ICONS = {
  undo: 'M7 5 3 9l4 4M3.5 9H12a5 5 0 0 1 0 10h-2',
  redo: 'M13 5l4 4-4 4M16.5 9H8a5 5 0 0 0 0 10h2',
  left: 'M3 5h14M3 9h9M3 13h14M3 17h9',
  center: 'M3 5h14M5.5 9h9M3 13h14M5.5 17h9',
  right: 'M3 5h14M8 9h9M3 13h14M8 17h9',
  justify: 'M3 5h14M3 9h14M3 13h14M3 17h14',
  bullets: 'M7 6h10M7 10h10M7 14h10M3.5 6h.01M3.5 10h.01M3.5 14h.01',
  numbers: 'M8 6h9M8 10h9M8 14h9M3 5l1.2-.8V8M3 11.5h2.2L3 14h2.3',
  checklist: 'M9 6h8M9 12h8M3 6l1.5 1.5L7 5M3 12l1.5 1.5L7 11',
  link: 'M8.5 11.5a3 3 0 0 0 4.2 0l2.6-2.6a3 3 0 0 0-4.2-4.2l-1 1M11.5 8.5a3 3 0 0 0-4.2 0l-2.6 2.6a3 3 0 0 0 4.2 4.2l1-1',
  clear: 'M5 5h10M10 5l-3 11M13 12l4 4M17 12l-4 4',
  keyboard: 'M2.5 6h15v9h-15zM5 9h.01M8 9h.01M11 9h.01M14 9h.01M6 12h8',
}

/** Formatting state of the selection, re-read on every transaction without re-rendering the editor. */
function useFormatState(editor: Editor) {
  return useEditorState({
    editor,
    selector: ({ editor: e }) => {
      const style = e.getAttributes('textStyle')
      const block = e.isActive('heading', { level: 1 })
        ? 'h1'
        : e.isActive('heading', { level: 2 })
          ? 'h2'
          : e.isActive('heading', { level: 3 })
            ? 'h3'
            : 'p'
      const align = (['center', 'right', 'justify'] as Alignment[]).find((a) =>
        e.isActive({ textAlign: a }),
      ) ?? 'left'
      return {
        bold: e.isActive('bold'),
        italic: e.isActive('italic'),
        underline: e.isActive('underline'),
        strike: e.isActive('strike'),
        link: e.isActive('link'),
        bulletList: e.isActive('bulletList'),
        orderedList: e.isActive('orderedList'),
        taskList: e.isActive('taskList'),
        block,
        align,
        font: typeof style.fontFamily === 'string' ? style.fontFamily : DEFAULT_FONT,
        size: typeof style.fontSize === 'number' ? style.fontSize : DEFAULT_FONT_SIZE,
        color: typeof style.color === 'string' ? style.color : '',
        highlight: typeof style.highlight === 'string' ? style.highlight : '',
        canUndo: e.can().undo(),
        canRedo: e.can().redo(),
        count: countText(e),
      }
    },
  })
}

interface Rove {
  tabIndex: number
  onFocus: () => void
  disabled: boolean
}

function Toggle({ tb, label, pressed, onClick, children, keys }: { tb: Rove; label: string; pressed: boolean; onClick: () => void; children: ReactNode; keys?: string }) {
  return (
    <button
      type="button"
      data-tb=""
      className="tb-button"
      aria-label={label}
      aria-pressed={pressed}
      title={keys ? `${label} (${keys})` : label}
      // Keep the editor's selection: the command refocuses it.
      onMouseDown={(e) => e.preventDefault()}
      onClick={onClick}
      {...tb}
    >
      {children}
    </button>
  )
}

function Action({ tb, label, onClick, children, keys, off = false }: { tb: Rove; label: string; onClick: () => void; children: ReactNode; keys?: string; off?: boolean }) {
  return (
    <button
      type="button"
      data-tb=""
      className="tb-button"
      aria-label={label}
      title={keys ? `${label} (${keys})` : label}
      onMouseDown={(e) => e.preventDefault()}
      // aria-disabled keeps it focusable, so the toolbar never loses its tab stop.
      aria-disabled={off || undefined}
      onClick={() => !off && onClick()}
      {...tb}
    >
      {children}
    </button>
  )
}

function Select({ tb, label, value, onChange, children, className = '' }: { tb: Rove; label: string; value: string; onChange: (v: string) => void; children: ReactNode; className?: string }) {
  return (
    <select data-tb="" className={`tb-select ${className}`} aria-label={label} title={label} value={value} onChange={(e) => onChange(e.target.value)} {...tb}>
      {children}
    </select>
  )
}

/**
 * The formatting toolbar (WAI-ARIA toolbar): one tab stop, arrow keys move
 * between controls, Home and End jump to the ends.
 */
export function Toolbar({
  editor,
  disabled,
  onLink,
  onShortcuts,
}: {
  editor: Editor
  disabled: boolean
  onLink: () => void
  onShortcuts: () => void
}) {
  const s = useFormatState(editor)
  const bar = useRef<HTMLDivElement>(null)
  const [active, setActive] = useState(0)
  let index = 0
  const rove = (): Rove => {
    const i = index++
    return { tabIndex: i === active ? 0 : -1, onFocus: () => setActive(i), disabled }
  }

  function onKeyDown(e: KeyboardEvent) {
    const controls = [...(bar.current?.querySelectorAll<HTMLElement>('[data-tb]:not(:disabled)') ?? [])]
    const at = controls.indexOf(document.activeElement as HTMLElement)
    if (at < 0) return
    const go = (i: number) => {
      e.preventDefault()
      const next = (i + controls.length) % controls.length
      setActive(next)
      controls[next].focus()
    }
    if (e.key === 'ArrowRight') go(at + 1)
    else if (e.key === 'ArrowLeft') go(at - 1)
    else if (e.key === 'Home') go(0)
    else if (e.key === 'End') go(controls.length - 1)
  }

  const run = (fn: (c: ReturnType<Editor['chain']>) => ReturnType<Editor['chain']>) => fn(editor.chain().focus()).run()
  const setStyle = (attr: StyleAttr, value: string | number | null) => run((c) => c.setStyle(attr, value))

  return (
    <div className="format-bar">
      <div ref={bar} role="toolbar" aria-label="Formatting" className="toolbar" onKeyDown={onKeyDown}>
        <Action tb={rove()} label="Undo" keys={`${MOD}+Z`} off={!s.canUndo} onClick={() => run((c) => c.undo())}>
          <Icon d={ICONS.undo} />
        </Action>
        <Action tb={rove()} label="Redo" keys={`${MOD}+${SHIFT}+Z`} off={!s.canRedo} onClick={() => run((c) => c.redo())}>
          <Icon d={ICONS.redo} />
        </Action>
        <span className="tb-sep" aria-hidden="true" />
        <Select
          tb={rove()}
          label="Text style"
          className="tb-select--style"
          value={s.block}
          onChange={(v) => run((c) => (v === 'p' ? c.setParagraph() : c.setHeading({ level: Number(v[1]) as 1 | 2 | 3 })))}
        >
          <option value="p">Normal text</option>
          <option value="h1">Heading 1</option>
          <option value="h2">Heading 2</option>
          <option value="h3">Heading 3</option>
        </Select>
        <Select tb={rove()} label="Font" className="tb-select--font" value={s.font} onChange={(v) => setStyle('fontFamily', v === DEFAULT_FONT ? null : v)}>
          {FONT_FAMILIES.map((f) => (
            <option key={f.id} value={f.id}>
              {f.label}
            </option>
          ))}
        </Select>
        <Select tb={rove()} label="Font size" className="tb-select--size" value={String(s.size)} onChange={(v) => setStyle('fontSize', Number(v) === DEFAULT_FONT_SIZE ? null : Number(v))}>
          {FONT_SIZES.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </Select>
        <span className="tb-sep" aria-hidden="true" />
        <Toggle tb={rove()} label="Bold" keys={`${MOD}+B`} pressed={s.bold} onClick={() => run((c) => c.toggleBold())}>
          <b>B</b>
        </Toggle>
        <Toggle tb={rove()} label="Italic" keys={`${MOD}+I`} pressed={s.italic} onClick={() => run((c) => c.toggleItalic())}>
          <i>I</i>
        </Toggle>
        <Toggle tb={rove()} label="Underline" keys={`${MOD}+U`} pressed={s.underline} onClick={() => run((c) => c.toggleUnderline())}>
          <u>U</u>
        </Toggle>
        <Toggle tb={rove()} label="Strikethrough" keys={`${MOD}+${SHIFT}+S`} pressed={s.strike} onClick={() => run((c) => c.toggleStrike())}>
          <s>S</s>
        </Toggle>
        <Select tb={rove()} label="Text colour" className="tb-select--color" value={s.color} onChange={(v) => setStyle('color', v || null)}>
          <option value="">Text colour</option>
          {TEXT_COLORS.map((c) => (
            <option key={c.id} value={c.id}>
              {c.label}
            </option>
          ))}
        </Select>
        <Select tb={rove()} label="Highlight" className="tb-select--color" value={s.highlight} onChange={(v) => setStyle('highlight', v || null)}>
          <option value="">Highlight</option>
          {HIGHLIGHTS.map((h) => (
            <option key={h.id} value={h.id}>
              {h.label}
            </option>
          ))}
        </Select>
        <Toggle tb={rove()} label="Insert link" keys={`${MOD}+K`} pressed={s.link} onClick={onLink}>
          <Icon d={ICONS.link} />
        </Toggle>
        <span className="tb-sep" aria-hidden="true" />
        {(
          [
            ['left', 'Align left', `${MOD}+${SHIFT}+L`],
            ['center', 'Align centre', `${MOD}+${SHIFT}+E`],
            ['right', 'Align right', `${MOD}+${SHIFT}+R`],
            ['justify', 'Justify', `${MOD}+${SHIFT}+J`],
          ] as const
        ).map(([a, label, keys]) => (
          <Toggle tb={rove()} key={a} label={label} keys={keys} pressed={s.align === a} onClick={() => run((c) => c.setTextAlign(a))}>
            <Icon d={ICONS[a]} />
          </Toggle>
        ))}
        <span className="tb-sep" aria-hidden="true" />
        <Toggle tb={rove()} label="Bulleted list" keys={`${MOD}+${SHIFT}+8`} pressed={s.bulletList} onClick={() => run((c) => c.toggleBulletList())}>
          <Icon d={ICONS.bullets} />
        </Toggle>
        <Toggle tb={rove()} label="Numbered list" keys={`${MOD}+${SHIFT}+7`} pressed={s.orderedList} onClick={() => run((c) => c.toggleOrderedList())}>
          <Icon d={ICONS.numbers} />
        </Toggle>
        <Toggle tb={rove()} label="Checklist" keys={`${MOD}+${SHIFT}+9`} pressed={s.taskList} onClick={() => run((c) => c.toggleTaskList())}>
          <Icon d={ICONS.checklist} />
        </Toggle>
        <Action tb={rove()} label="Clear formatting" keys={`${MOD}+\\`} onClick={() => run((c) => c.clearFormatting())}>
          <Icon d={ICONS.clear} />
        </Action>
        <span className="tb-sep" aria-hidden="true" />
        <Action tb={rove()} label="Keyboard shortcuts" keys={`${MOD}+/`} onClick={onShortcuts}>
          <Icon d={ICONS.keyboard} />
        </Action>
      </div>
      <p className="format-bar__count">
        {s.count.words} {s.count.words === 1 ? 'word' : 'words'}, {s.count.characters}{' '}
        {s.count.characters === 1 ? 'character' : 'characters'}
      </p>
    </div>
  )
}

/** Insert, change or remove the link on the selection. Only http, https and mailto are accepted. */
export function LinkDialog({ editor, onClose }: { editor: Editor; onClose: () => void }) {
  const id = useId()
  const current = editor.getAttributes('link').href as string | undefined
  const [value, setValue] = useState(current ?? '')
  const [error, setError] = useState<string | null>(null)
  const input = useRef<HTMLInputElement>(null)

  function apply(e: FormEvent) {
    e.preventDefault()
    const check = validateLinkInput(value)
    if (!check.ok) {
      setError(check.error)
      input.current?.focus()
      return
    }
    const chain = editor.chain().focus()
    if (editor.state.selection.empty && !editor.isActive('link')) {
      chain.insertContent({ type: 'text', text: value.trim(), marks: [{ type: 'link', attrs: { href: check.url } }] }).run()
    } else {
      chain.extendMarkRange('link').setLink({ href: check.url }).run()
    }
    onClose()
  }

  return (
    <Dialog title="Insert link" onClose={onClose} initialFocus={input}>
      <form className="link-form" onSubmit={apply} noValidate>
        <div className="field">
          <label htmlFor={`${id}-url`}>Web address</label>
          <input
            ref={input}
            id={`${id}-url`}
            value={value}
            inputMode="url"
            autoComplete="url"
            spellCheck={false}
            placeholder="https://example.com"
            aria-invalid={error ? true : undefined}
            aria-describedby={error ? `${id}-error` : undefined}
            onChange={(e) => setValue(e.target.value)}
          />
          {error && (
            <p className="field__error" id={`${id}-error`} role="alert">
              {error}
            </p>
          )}
        </div>
        <div className="link-form__actions">
          <button type="submit" className="button button--primary">
            Apply
          </button>
          {current && (
            <button
              type="button"
              className="button"
              onClick={() => {
                editor.chain().focus().extendMarkRange('link').unsetLink().run()
                onClose()
              }}
            >
              Remove link
            </button>
          )}
        </div>
      </form>
    </Dialog>
  )
}

const SHORTCUTS: [string, string][] = [
  ['Bold', `${MOD}+B`],
  ['Italic', `${MOD}+I`],
  ['Underline', `${MOD}+U`],
  ['Strikethrough', `${MOD}+${SHIFT}+S`],
  ['Insert link', `${MOD}+K`],
  ['Heading 1, 2, 3', `${MOD}+${ALT}+1, 2, 3`],
  ['Normal text', `${MOD}+${ALT}+0`],
  ['Align left, centre, right, justify', `${MOD}+${SHIFT}+L, E, R, J`],
  ['Numbered list', `${MOD}+${SHIFT}+7`],
  ['Bulleted list', `${MOD}+${SHIFT}+8`],
  ['Checklist', `${MOD}+${SHIFT}+9`],
  ['Clear formatting', `${MOD}+\\`],
  ['Undo', `${MOD}+Z`],
  ['Redo', `${MOD}+${SHIFT}+Z`],
  ['Keyboard shortcuts', `${MOD}+/`],
  ['Move between toolbar buttons', 'Left and right arrows'],
]

export function ShortcutsDialog({ onClose }: { onClose: () => void }) {
  return (
    <Dialog title="Keyboard shortcuts" onClose={onClose}>
      <table className="shortcuts">
        <caption className="visually-hidden">Keyboard shortcuts in the editor</caption>
        <tbody>
          {SHORTCUTS.map(([what, keys]) => (
            <tr key={what}>
              <th scope="row">{what}</th>
              <td>
                <kbd>{keys}</kbd>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </Dialog>
  )
}
