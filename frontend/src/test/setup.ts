import '@testing-library/jest-dom/vitest'
import { cleanup, configure } from '@testing-library/react'
import { afterEach, vi } from 'vitest'

// The default 1s asyncUtilTimeout is too tight when vitest runs many jsdom
// environments in parallel and they compete for CPU; findBy*/waitFor then time
// out despite the component eventually rendering. 5s survives load.
configure({ asyncUtilTimeout: 5000 })

// jsdom has no media pipeline. The bench tests assert element props and the
// synchronisation math, never sound. The stubs track `paused` so a play/pause
// assertion is meaningful; React events are fired explicitly by the tests.
if (typeof HTMLMediaElement !== 'undefined') {
  const setPaused = (element: HTMLMediaElement, paused: boolean) => {
    ;(element as unknown as { paused: boolean }).paused = paused
  }
  Object.defineProperty(HTMLMediaElement.prototype, 'play', {
    configurable: true,
    writable: true,
    value: function (this: HTMLMediaElement) {
      setPaused(this, false)
      return Promise.resolve()
    },
  })
  Object.defineProperty(HTMLMediaElement.prototype, 'pause', {
    configurable: true,
    writable: true,
    value: function (this: HTMLMediaElement) {
      setPaused(this, true)
    },
  })
  Object.defineProperty(HTMLMediaElement.prototype, 'load', {
    configurable: true,
    writable: true,
    value: function (this: HTMLMediaElement) {
      setPaused(this, true)
    },
  })
  // Writable data properties: assigning to an element creates its own value,
  // so each video/audio keeps an independent currentTime, duration, muted and
  // playbackRate instead of sharing one prototype value.
  for (const [property, initial] of [
    ['currentTime', 0],
    ['duration', 0],
    ['muted', false],
    ['paused', true],
    ['playbackRate', 1],
  ] as const) {
    Object.defineProperty(HTMLMediaElement.prototype, property, {
      configurable: true,
      writable: true,
      value: initial,
    })
  }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
