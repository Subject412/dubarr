/**
 * One column list per history ledger, shared by the History page and the
 * per-file card so arr's own "Date" label cannot drift back to "Finished" in
 * one copy while the other keeps it.
 */
export const EXTRACTION_HISTORY_COLUMNS = ['Donor file', 'Languages', 'Status', 'Date']

export const MUX_HISTORY_COLUMNS = [
  'Target file',
  'Language',
  'Offset',
  'Verdict',
  'Status',
  'Date',
]
