import { describe, expect, it } from 'vitest'
import { dubShortfallSentence } from '../lib/dub-shortfall'

describe('dub shortfall sentence (#536)', () => {
  it('says how long the dub ends before the film', () => {
    // The issue's own lab figures: 241 s and 853 s short.
    expect(dubShortfallSentence(241000)).toBe('The dub ends 4:01 before the film')
    expect(dubShortfallSentence(853000)).toBe('The dub ends 14:13 before the film')
  })

  it('rounds a sub-second value to one second, never zero', () => {
    expect(dubShortfallSentence(1)).toBe('The dub ends 0:01 before the film')
    expect(dubShortfallSentence(1001)).toBe('The dub ends 0:01 before the film')
  })

  it('pads the seconds but never the minutes, with no trailing period', () => {
    expect(dubShortfallSentence(10000)).toBe('The dub ends 0:10 before the film')
    expect(dubShortfallSentence(600000)).toBe('The dub ends 10:00 before the film')
    expect(dubShortfallSentence(600000).endsWith('.')).toBe(false)
  })
})
