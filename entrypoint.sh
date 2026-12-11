#!/bin/bash
set -e

if [[ $GITHUB_ACTIONS != "true" ]]; then
  exec /usr/bin/ghat "$@"
fi

VERB="${INPUT_VERB:-sweep}"

args=("$VERB" -d "${INPUT_DIRECTORY:-.}")

if [[ "$VERB" != "audit" ]]; then
  if [[ -n "$INPUT_FILE" ]]; then
    args=("$VERB" -f "$INPUT_FILE")
  fi
  if [[ "$INPUT_DRYRUN" == "true" ]]; then
    args+=(--dryrun)
  fi
fi

if [[ -n "$INPUT_STABLE" ]]; then
  if [[ ! "$INPUT_STABLE" =~ ^[0-9]+$ ]]; then
    echo "stable must be a whole number of days, got: $INPUT_STABLE" >&2
    exit 1
  fi
  case "$VERB" in
    audit | harden) echo "stable does not apply to $VERB; ignoring it" >&2 ;;
    *) args+=(--stable "$INPUT_STABLE") ;;
  esac
fi

if [[ -n "$INPUT_EXCLUDE" ]]; then
  args+=(--exclude "$INPUT_EXCLUDE")
fi

echo "running: ghat ${args[*]}"
exec /usr/bin/ghat "${args[@]}"
