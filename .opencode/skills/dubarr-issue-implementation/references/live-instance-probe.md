# Probing the running instance before planning

Use this before turning an operator's symptom list into units. The repo docs and the
handoff are snapshots; the live payloads decide what a UI unit can honestly promise.

## Procedure

1. Keep the API token in a 0600 env file outside the repo. Source it in the shell;
   never echo it into a report, commit or coder brief.
2. Verify the auth scheme with a status-code probe on a known route before scripting
   anything. Pass the token in `Authorization: Bearer <token>`; the alternative
   header named in older docs is ignored, so every route looks missing under it.
3. Record a baseline of reachable routes and representative rows: health, the
   movies list, the series list and the flat items list. Note which paths are
   absent before diagnosing a feature as broken.
4. Take authoritative totals from the movies/series payloads' `total` fields. A
   health/cache row count is a row count over the flat cache (movies plus every
   episode row), not a title count — summing it with another endpoint double-counts.
5. Check that fields a UI unit proposes to display are actually populated in the
   payload and in the store path. A row type that documents a field as unrecorded
   ships an empty column no matter how correct the component is; fix the producer
   first or drop the column from the unit's acceptance criteria.
6. Before asking the owner for an upstream credential, check whether the app already
   stores one (encrypted in its own vault, for example) and can perform the probe
   through its own API — that route tests the real integration without a secret
   handover. Only when the app cannot run the probe, give the owner a one-line curl
   to run and mark the claim OPEN. A correct-looking mapping in the repo is not
   proof the upstream response carries the field; do not present a data question as
   a confirmed product bug. Stop asking once the owner declines a handover.

## Recording the result

Write the probe results and the code-verified corrections to a durable workspace
file outside the repo. Put corrected premises at the top so downstream coder
briefs and the user's decision questions use them instead of the original wording.
