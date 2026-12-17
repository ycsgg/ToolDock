#!/bin/sh
export NODE_PATH="/opt/zk-node/node_modules${NODE_PATH:+:$NODE_PATH}"
exec /usr/local/bin/node "$@"
