/**
 * Static help copy for the System page. Presentation only — these strings are
 * never part of an API payload or stored settings.
 */
export const SYSTEM_HEALTH_HELP = {
  keyring:
    'Whether this machine has an OS keyring to hold dubarr\'s master key. "No" is normal in Docker and headless installs: the key is then kept in a protected file inside the data directory, and your secrets stay encrypted. It is not an error.',
} as const
