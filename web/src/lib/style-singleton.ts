// A drop-in replacement for `react-style-singleton` (aliased in vite.config.ts), so Radix's scroll-lock
// (react-remove-scroll) never adds a <style> element: the server's CSP is `style-src 'self'`, which blocks one.
// The real module's exports and behaviour are copied; the only change is that `stylesheetSingleton` adopts a
// constructable stylesheet (`document.adoptedStyleSheets`, which the CSP allows) instead of appending a <style>
// to <head>. Where CSSStyleSheet or adoptedStyleSheets is missing (an old browser, or jsdom), nothing is done:
// the only consequence is that the scroll lock's body[data-scroll-locked] rules aren't applied, so the page
// doesn't freeze scrolling while a dialog is open.

import * as React from 'react'

export interface StyleSheetSingleton {
  add(style: string): void
  remove(): void
}

interface Adoptable {
  adoptedStyleSheets?: CSSStyleSheet[]
}

/**
 * One stylesheet shared by every caller of `add`, kept while at least one is mounted: the first `add` creates
 * a CSSStyleSheet, writes the rules with replaceSync and adopts it on the document; the last `remove` takes it
 * out again. The style text is the one passed to the first `add` (as in the original module, which only writes
 * the text when the counter is 0).
 */
export function stylesheetSingleton(): StyleSheetSingleton {
  let counter = 0
  let sheet: CSSStyleSheet | null = null
  const supportsAdopted =
    typeof CSSStyleSheet !== 'undefined' &&
    typeof CSSStyleSheet.prototype.replaceSync === 'function' &&
    typeof document !== 'undefined' &&
    'adoptedStyleSheets' in document
  const add = (style: string) => {
    if (counter === 0 && supportsAdopted) {
      sheet = new CSSStyleSheet()
      sheet.replaceSync(style)
      const doc = document as Document & Adoptable
      doc.adoptedStyleSheets = [sheet, ...(doc.adoptedStyleSheets ?? [])]
    }
    counter++
  }
  const remove = () => {
    counter--
    if (counter <= 0 && sheet) {
      const doc = document as Document & Adoptable
      if (doc.adoptedStyleSheets) doc.adoptedStyleSheets = doc.adoptedStyleSheets.filter((s) => s !== sheet)
      sheet = null
    }
  }
  return { add, remove }
}

/**
 * A hook-like function: `useStyle(styles, isDynamic)` adds `styles` on mount and removes them on unmount; with
 * `isDynamic` the effect runs again whenever `styles` changes (the same dependency as the original module).
 */
export function styleHookSingleton(): (styles: string, isDynamic?: boolean) => void {
  const sheet = stylesheetSingleton()
  return function useStyle(styles: string, isDynamic?: boolean) {
    React.useEffect(function () {
      sheet.add(styles)
      return function () {
        sheet.remove()
      }
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [styles && isDynamic])
  }
}

/** A component version: `<StyleSingleton styles={...} dynamic />` uses `styleHookSingleton` and renders nothing. */
export function styleSingleton(): React.FC<{ styles: string; dynamic?: boolean }> {
  const useStyle = styleHookSingleton()
  const Sheet: React.FC<{ styles: string; dynamic?: boolean }> = ({ styles, dynamic }) => {
    useStyle(styles, dynamic)
    return null
  }
  return Sheet
}
