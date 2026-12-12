/**
 * The one sentence a short dub is ever called (#536). A constant-offset mux may
 * publish a track that ends before the film; this is how every surface says it,
 * so no row can invent a second phrasing.
 *
 * Minutes are not zero-padded, seconds are two digits, and there is no trailing
 * period. A recorded shortfall is never nothing, so a sub-second value still
 * reads `0:01`.
 */
export function dubShortfallSentence(ms: number): string {
  const totalSec = Math.max(1, Math.round(ms / 1000))
  const minutes = Math.floor(totalSec / 60)
  const seconds = totalSec % 60
  return `The dub ends ${minutes}:${String(seconds).padStart(2, '0')} before the film`
}
