#!/bin/sh
# Removes the forge of the quickstart. The folder $DEMO stays: it is a temporary folder.
docker rm -f -v proofmill-quickstart >/dev/null 2>&1 || true
