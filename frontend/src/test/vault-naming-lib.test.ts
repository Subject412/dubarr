import { describe, expect, it } from 'vitest'
import {
  MOVIE_SAMPLE,
  renderVaultStem,
  validateEpisodeTemplate,
  validateMovieTemplate,
} from '../lib/vault-naming'

/**
 * The path shapes the server refuses (#534): a separator anywhere, which also
 * covers absolute POSIX, UNC and drive paths, plus a template that is only "."
 * or "..". The card must refuse exactly these, before any save.
 */
const PATH_SHAPES = [
  '{Title}/x',
  '{Title}\\x',
  '{Title}/../../etc/x',
  '../../../{Title}',
  '/absolute/{Title}',
  '\\\\server\\share\\{Title}',
  'C:\\{Title}',
  '{Title}/..',
  '/',
  '\\',
]

const DOT_SHAPES = ['.', '..', '  .  ', ' .. ']

describe('vault naming path guard (#534)', () => {
  it('rejects every separator shape in both validators', () => {
    for (const raw of PATH_SHAPES) {
      for (const validate of [validateMovieTemplate, validateEpisodeTemplate]) {
        const error = validate(raw)
        expect(error, `validate(${JSON.stringify(raw)})`).not.toBeNull()
        expect(error).toContain('file name, not a path')
      }
    }
  })

  it('rejects a template that is only a dot or a double dot in both validators', () => {
    for (const raw of DOT_SHAPES) {
      for (const validate of [validateMovieTemplate, validateEpisodeTemplate]) {
        const error = validate(raw)
        expect(error, `validate(${JSON.stringify(raw)})`).not.toBeNull()
        expect(error).toContain('file name, not a path')
      }
    }
  })

  it('accepts the shipped defaults, token-only variants and literal punctuation', () => {
    for (const raw of [
      '{Title} ({Year}) [{Variant} {Codec} {Channels}]',
      '{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}]',
      '{Title} ({Year})',
      '{Title} - S{Season:00}E{Episode:00}',
      // A ".." inside ordinary literal text is not a path component.
      '{Title}...',
      'Movie..Extended',
      '{Title}..{Year}',
    ]) {
      expect(validateMovieTemplate(raw), `movie ${JSON.stringify(raw)}`).toBeNull()
      expect(validateEpisodeTemplate(raw), `episode ${JSON.stringify(raw)}`).toBeNull()
    }
  })

  it('cleans a separator in a token value instead of refusing the template', () => {
    expect(renderVaultStem('{Title}', { ...MOVIE_SAMPLE, title: 'A/B' })).toEqual({ stem: 'A B' })
  })
})
