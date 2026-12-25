import { render } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { styleHookSingleton, styleSingleton, stylesheetSingleton } from './style-singleton'

// jsdom implements constructable stylesheets (new CSSStyleSheet(), replaceSync, document.adoptedStyleSheets), so
// these tests run against the real thing. A stylesheet's rules are read through cssRules.

const adopted = () => document.adoptedStyleSheets

let initial: CSSStyleSheet[] = []

beforeEach(() => {
  initial = [...document.adoptedStyleSheets]
})

afterEach(() => {
  document.adoptedStyleSheets = initial
  vi.unstubAllGlobals()
})

const rulesOf = (sheet: CSSStyleSheet) =>
  Array.from(sheet.cssRules)
    .map((r) => r.cssText)
    .join('\n')

describe('stylesheetSingleton', () => {
  it('keeps the stylesheet adopted until the last remove (ref counted), and never adds a <style>', () => {
    const stylesBefore = document.querySelectorAll('style').length
    const sheet = stylesheetSingleton()
    sheet.add('body[data-scroll-locked] { overflow: hidden; }')
    const added = adopted().filter((s) => !initial.includes(s))
    expect(added).toHaveLength(1)
    expect(rulesOf(added[0])).toContain('overflow: hidden')
    sheet.add('body[data-scroll-locked] { overflow: hidden; }')
    // A second add doesn't adopt a second sheet (the first add's text is the one kept).
    expect(adopted().filter((s) => !initial.includes(s))).toHaveLength(1)
    sheet.remove()
    expect(adopted().filter((s) => !initial.includes(s))).toHaveLength(1)
    sheet.remove()
    expect(adopted().filter((s) => !initial.includes(s))).toHaveLength(0)
    expect(document.querySelectorAll('style').length).toBe(stylesBefore)
  })

  it('does nothing when constructable stylesheets are missing (an old browser)', () => {
    // Hide adoptedStyleSheets from the document and CSSStyleSheet from the global (jsdom has both).
    const desc = Object.getOwnPropertyDescriptor(Document.prototype, 'adoptedStyleSheets')
    delete (document as unknown as { adoptedStyleSheets?: unknown }).adoptedStyleSheets
    vi.stubGlobal('CSSStyleSheet', undefined)
    try {
      const stylesBefore = document.querySelectorAll('style').length
      const sheet = stylesheetSingleton()
      expect(() => {
        sheet.add('body { overflow: hidden }')
        sheet.remove()
        sheet.remove()
      }).not.toThrow()
      expect(document.querySelectorAll('style').length).toBe(stylesBefore)
    } finally {
      vi.unstubAllGlobals()
      if (desc) Object.defineProperty(Document.prototype, 'adoptedStyleSheets', desc)
    }
  })
})

describe('styleHookSingleton', () => {
  it('adds on mount and removes on unmount', () => {
    const useStyle = styleHookSingleton()
    function Lock() {
      useStyle('body { overflow: hidden }', false)
      return null
    }
    const { unmount } = render(<Lock />)
    const added = adopted().filter((s) => !initial.includes(s))
    expect(added).toHaveLength(1)
    expect(rulesOf(added[0])).toContain('overflow: hidden')
    unmount()
    expect(adopted().filter((s) => !initial.includes(s))).toHaveLength(0)
  })

  it('has the original effect dependency: [styles && isDynamic]', () => {
    // The real module's dependency is `[styles && isDynamic]`, which is `true` for any non-empty styles while
    // isDynamic is true, so a new styles string alone doesn't re-run the effect; turning isDynamic off does
    // (true -> undefined). The replacement must behave the same, since Radix relies on it.
    const useStyle = styleHookSingleton()
    function Lock({ styles, dynamic }: { styles: string; dynamic?: boolean }) {
      useStyle(styles, dynamic)
      return null
    }
    const mine = () => adopted().filter((s) => !initial.includes(s))
    const { rerender, unmount } = render(<Lock styles="a { color: red }" dynamic />)
    expect(mine()).toHaveLength(1)
    expect(rulesOf(mine()[0])).toContain('color: red')
    rerender(<Lock styles="b { color: blue }" dynamic />)
    expect(rulesOf(mine()[0])).toContain('color: red')
    rerender(<Lock styles="b { color: blue }" dynamic={false} />)
    expect(mine()).toHaveLength(1)
    expect(rulesOf(mine()[0])).toContain('color: blue')
    unmount()
    expect(mine()).toHaveLength(0)
  })
})

describe('styleSingleton', () => {
  it('renders nothing, adopts on mount and removes on unmount, with no <style> in the document', () => {
    const Sheet = styleSingleton()
    const stylesBefore = document.querySelectorAll('style').length
    const { container, unmount } = render(<Sheet styles="body[data-scroll-locked] { overflow: hidden !important }" />)
    expect(container.innerHTML).toBe('')
    const added = adopted().filter((s) => !initial.includes(s))
    expect(added).toHaveLength(1)
    expect(rulesOf(added[0])).toContain('data-scroll-locked')
    expect(document.querySelectorAll('style').length).toBe(stylesBefore)
    unmount()
    expect(adopted().filter((s) => !initial.includes(s))).toHaveLength(0)
  })
})
