#!/usr/bin/env bash
set -eu
case "$1" in
    idle) exec python3 -IB deploy/custom/idle.py ;;
    skills) exec python3 -B extensions/workspaces/jobs.py ;;
    backup|monitor) exec bash "deploy/custom/$1.sh" ;;
    *) exit 2 ;;
esac
