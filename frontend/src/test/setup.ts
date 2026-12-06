import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach } from 'vitest'

afterEach(() => {
  cleanup()
})

// jsdom has no layout; ProseMirror asks for it while scrolling a typed caret into view.
const noRects = () => ({ length: 0, item: () => null, [Symbol.iterator]: [][Symbol.iterator] }) as unknown as DOMRectList
Range.prototype.getClientRects = noRects
Element.prototype.getClientRects = noRects
document.elementFromPoint = () => null
const zeroRect = () => new DOMRect(0, 0, 0, 0)
Range.prototype.getBoundingClientRect = zeroRect
