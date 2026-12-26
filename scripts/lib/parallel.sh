#!/usr/bin/env bash
# Reusable parallel task runner with buffered logs and per-task timing.
# Sourced by scripts/verify.sh and scripts/git-hook-staged.sh.

PARALLEL_TMPDIR=""
PARALLEL_PIDS=()
PARALLEL_LABELS=()
PARALLEL_LOGS=()
PARALLEL_STARTS=()

parallel_init() {
  PARALLEL_TMPDIR="$(mktemp -d)"
  PARALLEL_PIDS=()
  PARALLEL_LABELS=()
  PARALLEL_LOGS=()
  PARALLEL_STARTS=()
}

parallel_cleanup() {
  if [[ -n "${PARALLEL_TMPDIR:-}" && -d "$PARALLEL_TMPDIR" ]]; then
    rm -rf "$PARALLEL_TMPDIR"
  fi
  PARALLEL_TMPDIR=""
}

parallel_run() {
  local label="$1"
  shift
  local idx="${#PARALLEL_PIDS[@]}"
  local log_file="${PARALLEL_TMPDIR}/${idx}.log"
  local start_ns
  start_ns="$(date +%s%N)"

  (
    rc=0
    "$@" || rc=$?
    date +%s%N >"${log_file}.end"
    exit "$rc"
  ) >"$log_file" 2>&1 &

  PARALLEL_PIDS+=("$!")
  PARALLEL_LABELS+=("$label")
  PARALLEL_LOGS+=("$log_file")
  PARALLEL_STARTS+=("$start_ns")
}

parallel_wait() {
  local failed=0
  local -a rcs=()
  local i pid label log_file start_ns end_ns elapsed_ms elapsed_s rc

  for i in "${!PARALLEL_PIDS[@]}"; do
    pid="${PARALLEL_PIDS[$i]}"
    label="${PARALLEL_LABELS[$i]}"
    log_file="${PARALLEL_LOGS[$i]}"
    start_ns="${PARALLEL_STARTS[$i]}"

    rc=0
    wait "$pid" || rc=$?
    rcs+=("$rc")

    if [[ -f "${log_file}.end" ]]; then
      end_ns="$(<"${log_file}.end")"
    else
      end_ns="$(date +%s%N)"
    fi
    elapsed_ms="$(((end_ns - start_ns) / 1000000))"
    elapsed_s="$((elapsed_ms / 1000)).$(((elapsed_ms % 1000) / 100))"

    if [[ "$rc" -eq 0 ]]; then
      printf '  [PASS] %-28s (%ss)\n' "$label" "$elapsed_s"
    else
      printf '  [FAIL] %-28s (%ss, exit %d)\n' "$label" "$elapsed_s" "$rc" >&2
      failed=1
    fi
  done

  if [[ "$failed" -ne 0 ]]; then
    for i in "${!PARALLEL_PIDS[@]}"; do
      if [[ "${rcs[$i]}" -ne 0 ]]; then
        label="${PARALLEL_LABELS[$i]}"
        log_file="${PARALLEL_LOGS[$i]}"
        printf '\n--- %s ---\n' "$label" >&2
        cat "$log_file" >&2
      fi
    done
  fi

  parallel_cleanup
  return "$failed"
}
