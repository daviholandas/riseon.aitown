#!/bin/sh
# Select one of the two Housekeeper Hub services. The compose service passes `api` or `poller` as the command.
set -eu
case "${1:-}" in
  api) exec python -m housekeeper_api ;;
  poller) exec python -m housekeeper_poller ;;
  *) echo "usage: entrypoint.sh api|poller" >&2; exit 64 ;;
esac
