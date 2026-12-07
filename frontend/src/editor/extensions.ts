import { Extension, type AnyExtension, type Editor } from '@tiptap/core'
import { TaskItem, TaskList } from '@tiptap/extension-list'
import { TextStyle } from '@tiptap/extension-text-style'
import StarterKit from '@tiptap/starter-kit'
import { CommentMark } from './commentMark'
import {
  alignStyle,
  FONT_FAMILIES,
  FONT_SIZES,
  fontFamilyStyle,
  fontSizeStyle,
  HIGHLIGHTS,
  highlightStyle,
  isAlignment,
  isAllowedHref,
  TEXT_COLORS,
  textColorStyle,
  type Alignment,
} from './formatting'

/** The text-style attributes the toolbar sets; values are ids from formatting.ts. */
export type StyleAttr = 'fontFamily' | 'fontSize' | 'color' | 'highlight'

declare module '@tiptap/core' {
  interface Commands<ReturnType> {
    safeFormatting: {
      /** Align the current paragraphs and headings. */
      setTextAlign: (alignment: Alignment) => ReturnType
      /** Set one text-style attribute on the selection (null removes it). */
      setStyle: (attr: StyleAttr, value: string | number | null) => ReturnType
      /** Remove inline formatting (keeps links, comments and structure). */
      clearFormatting: () => ReturnType
    }
  }
}

const styleOf = (s: string | null) => (s ? { style: s } : {})

/**
 * Formatting attributes with whitelisted rendering: the document holds ids,
 * and only known ids become CSS. Values written by other clients that are not
 * on the lists render as nothing, so no peer can inject styles.
 */
const SafeFormatting = Extension.create({
  name: 'safeFormatting',
  addGlobalAttributes() {
    return [
      {
        types: ['textStyle'],
        attributes: {
          fontFamily: {
            default: null,
            parseHTML: (el) => {
              const id = el.getAttribute('data-font')
              if (fontFamilyStyle(id)) return id
              const first = el.style.fontFamily.split(',')[0]?.replace(/['"]/g, '').trim().toLowerCase()
              return FONT_FAMILIES.find((f) => f.label.toLowerCase() === first)?.id ?? null
            },
            renderHTML: (a) => ({ ...styleOf(fontFamilyStyle(a.fontFamily)), ...(fontFamilyStyle(a.fontFamily) ? { 'data-font': a.fontFamily } : {}) }),
          },
          fontSize: {
            default: null,
            parseHTML: (el) => {
              const n = Number.parseFloat(el.style.fontSize)
              return (FONT_SIZES as readonly number[]).includes(n) && el.style.fontSize.endsWith('px') ? n : null
            },
            renderHTML: (a) => styleOf(fontSizeStyle(a.fontSize)),
          },
          color: {
            default: null,
            parseHTML: (el) => {
              const id = el.getAttribute('data-color')
              return TEXT_COLORS.some((c) => c.id === id) ? id : null
            },
            renderHTML: (a) => ({ ...styleOf(textColorStyle(a.color)), ...(textColorStyle(a.color) ? { 'data-color': a.color } : {}) }),
          },
          highlight: {
            default: null,
            parseHTML: (el) => {
              const id = el.getAttribute('data-highlight')
              return HIGHLIGHTS.some((h) => h.id === id) ? id : null
            },
            renderHTML: (a) => ({ ...styleOf(highlightStyle(a.highlight)), ...(highlightStyle(a.highlight) ? { 'data-highlight': a.highlight } : {}) }),
          },
        },
      },
      {
        types: ['paragraph', 'heading'],
        attributes: {
          textAlign: {
            default: 'left',
            parseHTML: (el) => (isAlignment(el.style.textAlign) ? el.style.textAlign : 'left'),
            renderHTML: (a) => styleOf(alignStyle(a.textAlign)),
          },
        },
      },
    ]
  },
  addCommands() {
    return {
      setTextAlign:
        (alignment) =>
        ({ commands }) =>
          isAlignment(alignment) &&
          ['paragraph', 'heading'].map((type) => commands.updateAttributes(type, { textAlign: alignment })).some(Boolean),
      setStyle:
        (attr, value) =>
        ({ chain }) =>
          value === null
            ? chain().setMark('textStyle', { [attr]: null }).removeEmptyTextStyle().run()
            : chain().setMark('textStyle', { [attr]: value }).run(),
      clearFormatting:
        () =>
        ({ chain }) =>
          chain()
            .unsetMark('bold')
            .unsetMark('italic')
            .unsetMark('underline')
            .unsetMark('strike')
            .unsetMark('code')
            .unsetMark('textStyle')
            .setTextAlign('left')
            .run(),
    }
  },
})

export interface ShortcutHandlers {
  onLink?: () => void
  onShortcuts?: () => void
}

/** Shortcuts beyond StarterKit's (bold, italic, underline, strike, headings and lists come with it). */
function shortcuts(handlers: ShortcutHandlers) {
  return Extension.create({
    name: 'formattingShortcuts',
    addKeyboardShortcuts() {
      const align = (a: Alignment) => () => this.editor.commands.setTextAlign(a)
      return {
        'Mod-\\': () => this.editor.commands.clearFormatting(),
        'Mod-Shift-l': align('left'),
        'Mod-Shift-e': align('center'),
        'Mod-Shift-r': align('right'),
        'Mod-Shift-j': align('justify'),
        'Mod-k': () => (handlers.onLink ? (handlers.onLink(), true) : false),
        'Mod-/': () => (handlers.onShortcuts ? (handlers.onShortcuts(), true) : false),
      }
    },
  })
}

/**
 * The document schema: everything that shapes stored content. Every client
 * build must agree on it (an older build stops at the content check rather
 * than deleting what it does not know).
 */
export function documentExtensions(handlers: ShortcutHandlers = {}): AnyExtension[] {
  return [
    // Yjs brings its own history; StarterKit's would fight it.
    StarterKit.configure({
      undoRedo: false,
      link: {
        openOnClick: false,
        autolink: true,
        defaultProtocol: 'https',
        protocols: ['mailto'],
        // Also checked when rendering links written by other clients.
        isAllowedUri: (url) => isAllowedHref(url),
        HTMLAttributes: { rel: 'noopener noreferrer nofollow', target: '_blank' },
      },
    }),
    TextStyle,
    SafeFormatting,
    TaskList,
    TaskItem.configure({ nested: true }),
    CommentMark,
    shortcuts(handlers),
  ]
}

/** Plain word and character counts of the document text. */
export function countText(editor: Editor): { words: number; characters: number } {
  const text = editor.state.doc.textBetween(0, editor.state.doc.content.size, ' ', ' ')
  const words = text.trim() ? text.trim().split(/\s+/).length : 0
  return { words, characters: editor.state.doc.textContent.length }
}
