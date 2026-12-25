#!/bin/sh
set -e

DEFAULT_YAML_LOCATION="/data/migrator.yaml"

# if migrator config file is not provided explicitly fallback to default location
if [ -z "$MIGRATOR_YAML" ]; then
  export MIGRATOR_YAML="$DEFAULT_YAML_LOCATION"
fi

if [ "$#" -eq 0 ]; then
  exec migrator -configFile "$MIGRATOR_YAML"
fi

exec migrator "$@"
