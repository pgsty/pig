# Inventory validation fixtures

`parity.json` records the expected diagnostic codes and pass/fail outcomes
for the native validator and the pinned Pigsty `bin/validate`.
`divergences.json` explains intentional differences. Use placeholders only.

Normal tests run offline with Go alone. To replay the historical validator
from a PIG checkout with Git history, Python 3 and PyYAML, run from the root.

```bash
(
  set -e
  validator=$(mktemp)
  trap 'rm -f "$validator"' EXIT
  git show e1a2da91bdcd0be1fb8605cade1805a59b74af7b:inventory/testdata/validate/legacy_validate.py > "$validator"
  PIG_TEST_LEGACY_VALIDATE="$validator" go test ./inventory -run '^TestPinnedLegacyParityAndDivergenceRegistry$' -count=1
)
```

The test verifies the SHA-256 in `parity.json` before running the script.
`corpus-baseline.json` records the Pigsty revision, file list, diagnostic counts
and verification command for the separate `PIGSTY_CONF_DIR` corpus test.
