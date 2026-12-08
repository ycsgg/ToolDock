#!/bin/sh
base_tag() {
  printf 'base-v1(%s)' "${LAYER_BASE_TAG:-unset}"
}

base_upper() {
  tr '[:lower:]' '[:upper:]'
}
