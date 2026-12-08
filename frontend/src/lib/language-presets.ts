/**
 * Friendly labels for the reserved Reference Language tokens (GLOSSARY).
 *
 * Lives beside the help copy rather than in a page so Settings and the setup
 * wizard offer exactly the same one-click entries: two literal lists would drift
 * the moment one page gains a token. `org` is meaningful in all three groups;
 * `all` only where reference languages are edited.
 *
 * One string per token: `label` is the preset button text (value + explanation)
 * and `description` is the same explanation the stored chip's tooltip shows, so
 * the two cannot drift.
 */
function tokenPreset(value: string, description: string) {
  return { value, label: `${value} — ${description}`, description }
}

export const ORIGINAL_TOKEN_PRESETS = [
  tokenPreset('org', 'original language from *arr'),
] as const

export const REFERENCE_TOKEN_PRESETS = [
  ...ORIGINAL_TOKEN_PRESETS,
  tokenPreset('all', 'any shared language'),
] as const
