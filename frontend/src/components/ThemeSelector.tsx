import { useId } from 'react'
import { THEME_PREFERENCES, useTheme, type ThemePreference } from '../lib/theme'
import { Field, Select } from './ui'

const labels: Record<ThemePreference, string> = {
  light: 'Light',
  dark: 'Dark',
  system: 'System',
}

/**
 * Theme for this browser, rendered in the account menu. Client-side only: the
 * preference lives in localStorage so it also covers /login and /setup. The
 * select itself is the current value, so there is no separate current-theme line.
 */
export function ThemeSelector() {
  const selectId = useId()
  const { preference, setPreference } = useTheme()

  return (
    <Field
      label="Theme"
      htmlFor={selectId}
      hint="System will use your OS Theme to set Light or Dark mode."
    >
      <Select
        id={selectId}
        value={preference}
        onChange={(event) => setPreference(event.target.value as ThemePreference)}
      >
        {THEME_PREFERENCES.map((option) => (
          <option key={option} value={option}>
            {labels[option]}
          </option>
        ))}
      </Select>
    </Field>
  )
}
