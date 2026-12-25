import { cleanup } from '@testing-library/react'
import { afterEach, beforeEach, vi } from 'vitest'

// jsdom stubs that CodeMirror and Radix need. The browser has all of these; tests never lay anything out.

function installStubs() {
  // CodeMirror measures ranges to place its cursor and tooltips.
  Range.prototype.getClientRects = function getClientRects() {
    return Object.assign([], { item: () => null }) as unknown as DOMRectList
  }
  Range.prototype.getBoundingClientRect = function getBoundingClientRect() {
    return new DOMRect(0, 0, 0, 0)
  }

  // Radix and CodeMirror ask what is under the pointer.
  document.elementFromPoint = () => null

  // CodeMirror and Radix observe their own size.
  class ResizeObserverStub {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal('ResizeObserver', ResizeObserverStub)

  // The editor's theme follows prefers-color-scheme.
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    }) as MediaQueryList

  // cmdk scrolls the selected item into view; the router restores scroll on navigation.
  Element.prototype.scrollIntoView = function scrollIntoView() {}
  window.scrollTo = () => {}

  // Radix uses pointer capture while dragging.
  Element.prototype.hasPointerCapture = () => false
  Element.prototype.releasePointerCapture = () => {}
  Element.prototype.setPointerCapture = () => {}
}

beforeEach(() => {
  installStubs()
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
