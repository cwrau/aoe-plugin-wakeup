#!/usr/bin/env bash
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cp "$here"/*.mjs "$work"/
export E2E_WORK="$work"
export E2E_ROOT="$(cd "$here/../.." && pwd)"
nix-shell -p playwright-test playwright-driver.browsers --run '
  export PLAYWRIGHT_BROWSERS_PATH="$(nix-build "<nixpkgs>" -A playwright-driver.browsers --no-out-link)"
  export PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=true
  modules="$(dirname "$(dirname "$(readlink -f "$(command -v playwright)")")")/lib/node_modules"
  ln -sfn "$modules" "$E2E_WORK/node_modules"
  playwright test -c "$E2E_WORK/playwright.config.mjs" --output "$E2E_WORK/results"
'
