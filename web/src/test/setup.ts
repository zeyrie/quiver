import { cleanup, configure } from '@testing-library/react'
import Module from 'node:module'
import { afterEach, beforeEach, vi } from 'vitest'

import * as styleSingleton from '@/lib/style-singleton'

// The first test in a file loads the page's code (CodeMirror, Radix) before anything renders; with test files
// running in parallel on a busy machine that took longer than the default 1 s budget of findBy*/waitFor, so the
// first list test in a file failed at random. A longer budget doesn't slow passing tests: they resolve as soon as
// the element appears.
configure({ asyncUtilTimeout: 5000 })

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

// In the app, vite.config.ts aliases react-style-singleton to our replacement (src/lib/style-singleton.ts) so
// Radix's scroll lock adopts a constructable stylesheet instead of adding a <style> that the CSP blocks. In
// tests, Radix's CommonJS chain (react-remove-scroll -> react-remove-scroll-bar's es5 build) is loaded by Node's
// own require, which doesn't consult Vite's aliases; route any require of the package to the same module.
const moduleAny = Module as unknown as {
  _load: (request: string, parent: unknown, isMain: boolean) => unknown
}
const originalLoad = moduleAny._load
moduleAny._load = function load(request: string, parent: unknown, isMain: boolean) {
  if (request === 'react-style-singleton') return styleSingleton
  return originalLoad.call(this, request, parent, isMain)
}

beforeEach(() => {
  installStubs()
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
