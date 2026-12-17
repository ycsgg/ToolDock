#!/bin/sh
# Wrapper around binwalk so extraction (-e / -D / -M) works seamlessly inside root ToolDock pods.
if [ "$(id -u)" = "0" ] && [ "$#" -gt 0 ]; then
  add_run_as=1
  for arg in "$@"; do
    case "$arg" in
      --run-as|--run-as=*|-h|--help)
        add_run_as=0
        break
        ;;
    esac
  done
  if [ "$add_run_as" = "1" ]; then
    exec /usr/bin/binwalk.real --run-as=root "$@"
  fi
fi
exec /usr/bin/binwalk.real "$@"
