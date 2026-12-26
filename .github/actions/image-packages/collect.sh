#!/bin/sh
# Run in a disposable copy of the built image. Refresh only the package lists.
set -eu
export LC_ALL=C
apt-get update --error-on=any -qq >&2
dpkg-query -W -f='${db:Status-Status} ${Package}\n' > /tmp/package-status
awk '$1 == "installed" { print $2 }' /tmp/package-status > /tmp/installed
wc -l < /tmp/installed
xargs -r apt-cache policy < /tmp/installed
echo END
