#!/usr/bin/env bash
set -euo pipefail
exec bash "$(dirname "${BASH_SOURCE[0]}")/deploy-environment.sh" pki-doctor --environment dev "$@"
